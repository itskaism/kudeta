# Package `mcphttp` — behavior specification

Independent reimplementation target. Derived from observed client/server behavior (the
inherited tests plus a streamable-HTTP fake server) and from the call sites in `server/`.
Wire details follow the MCP transports.

Purpose: connect to a remote MCP server over HTTP so its tools can be surfaced in the same
`actool.CoreTool` shape as stdio MCP (`mcp__<server>__<tool>`), for two transports:

- **Streamable HTTP** (protocol `2025-06-18`): one JSON-RPC frame per HTTP POST; the server
  answers with `application/json` or a one-shot `text/event-stream`.
- **Legacy SSE** (protocol `2024-11-05`): a long-lived `GET <sseURL>` stream announces a
  POST endpoint via a `data:` event; JSON-RPC responses arrive asynchronously on the stream.

## Exported surface

```go
func ToolName(server, name string) string      // "mcp__" + server + "__" + name
func New(ctx context.Context, server, url string, headers map[string]string, insecure bool, timeoutSeconds int) (*Client, error)
func NewSSE(ctx context.Context, server, sseURL string, headers map[string]string, insecure bool) (*Client, error)
func (c *Client) Tools(ctx context.Context) ([]actool.CoreTool, error)
func (c *Client) Call(ctx context.Context, tool string, args any) (string, error)
func (c *Client) Close() error
```

Callers: `server.connectMCP` (`New`, `NewSSE`, then `Tools`, `Close`), `server.scopeSentryClient`
/ `syncSSESStatus` (`New`, `Tools`, `Call`, `Close`). Signatures and the `CoreTool` return type
must stay.

## Protocol constants

`protocolVersion = "2025-06-18"`, `legacySSEProtocolVersion = "2024-11-05"`.

## JSON-RPC frames

Request: `{"jsonrpc":"2.0","id":N,"method":M,"params":P}`; `id` is omitted for notifications
(`omitempty`). Response: `{"jsonrpc":"2.0","id":N,"result":R}` or `{"jsonrpc":"2.0","id":N,"error":{"code":C,"message":S}}`.
An error frame is surfaced as `*rpcError` whose `Error()` is `"mcp rpc error <code>: <message>"`.

Ids are allocated per client under `mu`, starting at 1, monotonically.

## Header normalization (`New`/`NewSSE`)

Each key is `strings.TrimSpace`d; an empty result or a key containing `\r`/`\n` fails with
`invalid HTTP header name "<original key>"`. Values are kept verbatim. Trimmed duplicates
collapse (last wins). Cleaned headers are attached to every request the client makes,
including the SSE GET and the session DELETE; the client's own transport headers win only by
being set first.

## Streamable HTTP (`New`)

1. Normalize headers; build `http.Client{Timeout: t}` where `t` is `timeoutSeconds` seconds,
   or 120 s when `timeoutSeconds <= 0`. With `insecure`, install a transport with
   `TLSClientConfig{InsecureSkipVerify: true}`.
2. Store `server`, `url`, headers, protocol `2025-06-18`, then `initialize(ctx)`; on error
   return `nil, err` (no cleanup needed — nothing is streaming yet).

`initialize` calls `initialize` with `protocolVersion`, empty `capabilities`, and
`clientInfo{"name":"kudeta","version":"0.2"}`, then notifies `notifications/initialized` with
empty params. A failure in either step is returned.

### POST/round-trip

For every request:

- Body is the marshalled JSON-RPC frame.
- Headers: `Content-Type: application/json`, `Accept: application/json, text/event-stream`,
  `MCP-Protocol-Version: <protocol>` (blank protocol falls back to `protocolVersion`), the
  configured headers, and `Mcp-Session-Id` when a session id is known.
- If the client has no session id and the response carries `Mcp-Session-Id`, store it (only
  then; it is never overwritten).
- Any status outside 200–299 → `"mcp http <status>: <snippet>"`, snippet = up to 2048 bytes of
  body, trimmed.
- Notifications stop there and return `nil` (the server is expected to answer 202 with no body).
- Requests inspect `Content-Type`: `text/event-stream` prefix → `parseSSE(body, id)`; otherwise
  decode one JSON response, failure → `"mcp: decode json response: <err>"`.

`call` allocates the id, round-trips, and returns `"mcp: empty response for <method>"` on nil,
the `*rpcError` on an error frame, else the raw `result`.

## `parseSSE(r io.Reader, wantID int) (*rpcResponse, error)`

Line scan with a 64 KiB initial / 8 MiB maximum buffer. `data:` lines accumulate
(`TrimSpace` of the value, concatenated without separator); a blank line flushes: parse JSON,
drop unparseable payloads and payloads whose `id != wantID`, return the first match. At EOF
flush once more, then return the scanner error, else `"mcp: no matching response in event stream"`.

## Legacy SSE (`NewSSE`)

1. Normalize headers; build `http.Client` **without** a timeout (the stream is long-lived);
   apply `insecure` the same way.
2. `context.WithCancel(context.Background())` stream context; GET `sseURL` with
   `Accept: text/event-stream` plus configured headers. Non-2xx → `"mcp sse http <status>: <snippet>"`.
3. Read the stream with a `bufio.Reader` through `readSSEEndpoint`: skip lines until the first
   non-empty `data:` payload; return it as-is when absolute, otherwise resolve it against
   `sseURL`. Errors: `"mcp sse endpoint: <err>"` (read failure) and
   `"mcp sse endpoint URL: <err>"` (unparseable).
4. Build the client (`legacySSE: true`, `messageURL`, `streamBody`, `streamCancel`,
   `streamDone`, empty `pending`, buffered `streamErr`), start `readStream(reader)`, then
   `initialize(ctx)`; failure → `Close()` and return the error.

`readStream` closes `streamDone` on exit. It scans lines; `data:` frames are unmarshalled
into `rpcResponse` and only frames with a non-zero `id` are considered. A matching pending
channel is removed under `pendingMu` and receives the response (buffered, size 1). On read error
it pushes the error into `streamErr` (non-blocking) unless it is `context.Canceled`.

`legacyRoundTrip` serializes all legacy calls with `legacyMu` (held for the whole call,
including the wait). Requests register `pending[id]` before POSTing and remove it afterwards;
notifications skip registration. It POSTs to `messageURL` with `Content-Type: application/json`
and `Accept: application/json`; non-2xx → `"mcp sse http <status>: <snippet>"`; notifications
return `nil`. Otherwise it waits for the pending response, `"mcp sse stream: <err>"` from
`streamErr`, or `ctx.Done()` (returns `ctx.Err()`).

## `Tools`

Calls `tools/list`, decodes `{"tools":[{"name","description","inputSchema"}]}`, and wraps each.
A nil `inputSchema` becomes `{"type":"object"}`. Each wrapper is `actool.Build` with:

- `Name: ToolName(server, name)`, `Description`, `Schema`.
- `Permissions`: always `permission.AskUser("call MCP tool " + fullName + "?")`.
- `Run`: unmarshals `input` into `any` (ignoring the error, so empty input stays nil), calls
  `tools/call` with `{"name": <remote name>, "arguments": args}`.
  - transport/RPC error → `actool.Errorf("Error: " + err.Error())` with a nil Go error.
  - non-JSON result → `actool.Errorf("Error: bad MCP response: " + err.Error())`.
  - otherwise concatenate every `content[].text`, run it through `actool.Capture(tc, text)`,
    and return one text block with the server's `isError`.

## `Call`

Same `tools/call` frame, but bypasses permissions (batch jobs). Decodes the same envelope;
malformed → `"bad MCP response: <err>"`. Concatenates `content[].text`. If `isError`, returns
the text plus `"mcp tool \"<tool>\" error: <text>"`. Otherwise `(text, nil)`.

## `Close`

- Legacy: cancel the stream context, close the body, wait for `streamDone` or one second, return
  `nil`.
- Streamable: read the session id; without one return `nil`. Otherwise `DELETE <url>` with
  `Mcp-Session-Id` and the configured headers, ignore request/transport errors, close any
  response body, return `nil`.

## Invariants

- `nextID`, `sessionID`, `pending` and the legacy serialization are mutex-guarded; the SSE
  reader goroutine and callers may run concurrently.
- Notifications never wait for a body and never occupy a pending slot.
- Configured headers reach the GET stream, every POST, and DELETE.
- Errors never panic on a nil body; `Client.Close` is best-effort and always nil.
