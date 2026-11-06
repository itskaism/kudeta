# agent provider & run capture: behavior spec

Status: spec written 2026-11-01 from behavior and call sites in `server/`,
`llmrec/`, `intercept/`, `guard/` and the existing suite. The implementation is
authored against this document. Every file carries `SPDX-License-Identifier: AGPL-3.0-or-later`.

## Scope

| file | responsibility |
|---|---|
| `provider.go` | environment/UI config resolution, provider construction, quota classification, HTTP client and connection test |
| `capture.go` | SDK event stream → activity records, live/cumulative metering, approval audit context |
| `provider_*_test.go`, `capture_*_test.go`, `proxyenv_test.go` | the contract below |

Other layers are separate slices; `proxyEnv` lives in `worker.go` (test only here).

## Config

`Config` fields and JSON-free tags are fixed:

`Format llm.Format`, `BaseURL`, `APIKey`, `Model`, `Proxy`,
`RatePerSecond`, `RatePerMinute`, `ContextWindowK`, `ThinkingType`,
`ReasoningEffort`, `Stream`, `MaxTokens`, `MaxTokensField`, `SessionHeaderKey`,
`Retry RetryConfig`.

* `Proxy` is trimmed. Empty means direct and must NOT fall back to the
  `*_PROXY` environment variables. Accepted schemes are `http`, `https` and
  `socks5`; a missing scheme and any other scheme are errors naming the value.
* `RatePerSecond`/`RatePerMinute` (0 = unlimited) install one shared limiter on
  the provider instance, so every agent sharing it shares the bound.
* `ContextWindowK` is local-only; it is never sent. `CompactionWindow` returns
  tokens: `<=0` → 200_000, below 32 → 32_000, above 1000 → 1_000_000, else
  `K*1000`; `compactionConfig` yields 200_000 for non-positive input.
* `ThinkingType`/`ReasoningEffort` pass through verbatim, independently; empty
  sends no field.
* `Stream` defaults true in both resolvers; `false` selects `Complete` and maps
  to `NonStreaming: !Stream` on the connection test.
* `MaxTokens` is a per-reply cap carried per round; `MaxTokensField` only
  chooses the wire key (`""` = `max_tokens`, else `max_completion_tokens`).
* `SessionHeaderKey` makes the transport set that header to the current
  `transcript.SessionIDFrom(ctx)` value. Empty or missing id sends nothing.
* `RetryConfig` attempts: 0 = SDK default, negative = off, positive = value.
  Intervals: 0 = exponential ladder, positive = fixed. Fields map to
  `MaxRetries`, `RetryInterval`, `EmptyResponseRetries`,
  `EmptyResponseInterval`.

`FormatOllama` is the keyless local sentinel (`DefaultOllamaBaseURL`
`http://127.0.0.1:11434/v1`). `NeedsAPIKey` is false only for it. On the wire
Ollama uses `llm.FormatOpenAI`; `NewProvider` supplies the default base and the
`"ollama"` placeholder key so the SDK can never fall back to public OpenAI.
`Provider()` returns `anthropic`, `openai`, `openai-responses` or `ollama`.

## Resolution

`FromEnv` reads `KUDETA_LLM_PROVIDER`; empty infers `anthropic` from
`ANTHROPIC_API_KEY`, else `openai` from `OPENAI_API_KEY`, else returns
`false`. It reads `KUDETA_LLM_BASE_URL`, `KUDETA_LLM_MODEL`, trimmed
`KUDETA_LLM_PROXY` and `KUDETA_LLM_STREAM` (`0/false/off/no`, case-insensitive,
trimmed, disables streaming; anything else streams). Default models: `gpt-4o`,
`gpt-5`, `llama3.2`, `claude-opus-4-8`. Ollama defaults the base URL and does
NOT inherit `OPENAI_API_KEY`. A cloud format without its key returns `false`;
Ollama never gates on a key.

`ConfigFrom(provider, model, baseURL, apiKey, proxy)` trims every input and
defaults unknown providers to Anthropic. It strips one trailing known endpoint
suffix from the base URL (`/chat/completions` for openai/ollama, `/responses`
for openai-responses, `/v1/messages` for anthropic), then trailing slashes.
An empty Ollama base becomes the default; any non-empty Ollama base gains `/v1`
unless already suffixed. `Stream` starts true.

## Construction

`NewProvider` builds the HTTP client first and returns its error unchanged.
It then fills `llm.Config` field-for-field (format mapping above, key defaults,
model, client, thinking, effort, token-field, retry values) and calls
`llm.NewProvider`. The rate limiter is attached only when either rate is set.

## Quota failover

`IsQuotaExhaustedMessage` lower-cases its input. It returns false first when a
401, 403 or 5xx is named (`status`/`http` optionally `code`, `=` or `:`), or
when a transient rate limit is named (`rpm`, `tpm`, `rpd`, `qps`, quota metric,
`rate limit`, `too many requests`, requests/tokens per minute or second,
generate-requests-per-minute). Explicit exhaustion markers then return true:
`insufficient_quota`, `quota_exceeded`, `quota exceeded`, `quota exhausted`,
`exceeded your current quota`, `billing_hard_limit_reached`,
`billing hard limit`, `billing_not_active`, `credit balance`,
`insufficient credit`, `insufficient balance`, `balance is too low`,
`payment required`, `status 402`, `insufficient funds`, `out of credit`,
`credit used up`, `in arrears`. Finally `resource_exhausted` is true only
without `rate limit`/`too many requests`.

`quotaAwareTransport` sets the optional session header, snapshots the outgoing
body into `llmrec.CaptureFrom(ctx)` (when present), delegates, tees the response
into that capture and leaves non-429 responses alone. A 429 body is read,
closed, replaced by a fresh reader of the same bytes with the corrected length
(read errors pass the original through), then classified: explicit exhaustion
becomes `402 Payment Required`, everything else stays 429. With no capture the
request snapshot is a no-op and `SetRequest` is nil-safe.

`requestBodySnapshot` uses `req.GetBody`; missing, erroring or unreadable
bodies yield `""`. The transport client clones `http.DefaultTransport`.

## Connection test

`TestConnection` builds the provider, bounds the call at 30 seconds, attaches a
fresh capture and logs it on return. It attaches a one-time
`conntest-<random>` session id so session-header endpoints behave exactly as in
conversation, then runs one bypass-permission turn (`MaxTurns: 1`,
`MaxTokens: 8192`) with a terse "output OK" system prompt. Latency is measured
around the run. A returned error propagates; a whitespace-only reply is an
error ("no content").

`logTestConnection` logs one line per captured attempt (status and body) or one
when nothing was sent; `clipBody` trims, maps empty to `(empty)` and caps at
4096 bytes with a truncation marker.

## Run capture

`captureRun` opens an `agentcore.Session`, defers `Close`, and delegates to
`captureRunSession`. The session variant starts an `intercept.WithTrace` with
the input and `approvalHistory(s.Messages())`, finishes it on return, and wraps
the caller's emitter: text and tool-result records also enter the trace.

Records are `db.Activity` values. Consecutive text/thinking deltas coalesce per
kind; a flush trims, drops empty buffers, and emits one record with a
`firstLine(_, 200)` summary and the whole text as detail. Tool-use names are
remembered per id and label later results. Usage events emit a non-rendered
`usage` record with per-turn token pointers and do NOT flush the text buffer.
A result terminal records the final text, a terminal rendering when the text is
empty or the reason is aborted-tools/aborted-streaming, `IsError` from the
terminal error, and cumulative token pointers; a buffered tail identical to the
terminal text is dropped first. `sidequestion.Finish` runs for every terminal
reason except aborted-streaming. The final flush always runs.

An iteration error flushes; with a cancelled context it emits a result carrying
the last usage and `terminalText` for `ctx.Err()` and returns that error, else an
`execution error:` result and the error. Final text, reason and error return.

`activityWithUsage` copies all four token pointers when usage is non-nil (else
untouched). `blocksText` joins text blocks with newlines. `firstLine` trims, cuts
at the first newline and rune-caps with `…`. `approvalHistory` keeps text,
tool-use (name, id, input) and tool-result (id, text, error) entries only.

## Invariants

* No capture is indistinguishable from the pre-recording transport; a quota 429
  is normalized once, its body readable, and raw wire bytes match the server's.
* Metering survives failure and cancellation as one result record.
* Proxy configuration never silently falls back to the environment.