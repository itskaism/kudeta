---
name: protocols
description: Invoke when the scope exposes websockets, SSE, gRPC, GraphQL, or QUIC/HTTP-3.
---

# Streaming and RPC protocols

These surfaces are usually behind the same auth as HTTP but enforce it worse.
Test the handshake, then the per-message authorization — one good upgrade does not
prove the frames are checked.

## Websocket

Handshake first, with the target's own cookies, and read the status:

```sh
curl -si -N --http1.1 -H 'Connection: Upgrade' -H 'Upgrade: websocket' \
  -H "Sec-WebSocket-Key: $(openssl rand -base64 16)" -H 'Sec-WebSocket-Version: 13' \
  -H 'Cookie: <cookie>' https://<host>/<path>
```

`101` means open; `401/403` at the handshake is auth, `200` is a plain HTTP route
(a wrong path). Then drive frames:

```sh
websocat -v -H 'Cookie: <cookie>' wss://<host>/<path>
websocat -v --protocol graphql-ws wss://<host>/<path> < frames.jsonl
```

- Auth bypass checks: same URL with no cookie, cookie from a different user, and a
  foreign `Origin`. A handshake that accepts any origin is CSRF-able if the cookie
  is not `SameSite`.
- Subprotocol confusion: offer `graphql-ws`, `graphql-transport-ws`, `mqtt`,
  `binary` in turn; a server that ignores the header often falls into a different
  parser.
- Authorization is per frame: subscribe, then replay another tenant's IDs in the
  payload. The handshake told you nothing.
- `-v` prints the frames both ways; keep the transcript in the fact.

Raw fallback when websocat is blocked: `curl -sN --http1.1` with the headers above,
or `openssl s_client -quiet -connect <host>:443` after a manual handshake.

## SSE

```sh
curl -sN -H 'Accept: text/event-stream' -H 'Cookie: <cookie>' https://<host>/<path>
```

- Check the unauthenticated stream, then `Last-Event-ID: <n>` replay (a server that
  trusts the header replays another stream's backlog).
- A stream that never closes and never heartbeats is a resource-exhaustion lead, not
  a bug by itself; note the event rate.
- Event payloads often carry more fields than the REST twin — diff them.

## gRPC

Reflection first; without it you need the `.proto` (external, from the client
bundle or source).

```sh
grpcurl -plaintext <host>:<port> list
grpcurl -plaintext <host>:<port> describe <service>
grpcurl -plaintext -d '{"id":"1"}' <host>:<port> <service>/<Method>
grpcurl -plaintext -H 'authorization: Bearer <token>' <host>:<port> list
```

- `list` returning `server does not support the reflection API` still proves gRPC;
  switch to `-proto <file.proto>` and name the service from the client.
- TLS: `-insecure` for self-signed, `-cacert` when the chain matters.
- Try every method without auth metadata, then with a token from another role. gRPC
  servers frequently gate the gateway but not the method.
- `-d` with an empty body (`{}`) is the safe probe; unknown fields are rejected, so
  read the descriptor before crafting.
- grpcurl against etcd or another well-known service: use its packaged proto
  (`-proto`), do not guess field numbers.

## GraphQL

Introspection is the map; run it before anything else:

```sh
curl -s https://<host>/graphql -H 'content-type: application/json' \
  -d '{"query":"{__schema{queryType{fields{name args{name}}}}}"}' | jq .
```

`graphql-cop` (external; a single script, not a PyPI package) automates the
standard set. Fetch it into the work dir, which is writable:

```sh
git clone --depth 1 https://github.com/dolevf/graphql-cop .tools/graphql-cop
pip install --no-cache-dir --target .tools -r .tools/graphql-cop/requirements.txt
export PYTHONPATH="$PWD/.tools${PYTHONPATH:+:$PYTHONPATH}"
python3 .tools/graphql-cop/graphql-cop.py -t https://<host>/graphql -o json \
  -H '{"Authorization":"Bearer <token>"}'
```

- Read what it reports, then confirm by hand: introspection enabled, field
  suggestions (`{ usr { id } }` → "did you mean user"), alias/batch DoS,
  `GET` query execution, and CSRF via `content-type: application/x-www-form-urlencoded`.
- Auth: repeat one known query with no token, an expired token, and a low-privilege
  token. GraphQL commonly authorizes per resolver — the same query can leak on one
  field and 200 with `null` on another.
- Batching: `[{"query":"..."},{"query":"..."}]` in one POST is both a brute-force
  amplifier and a rate-limit bypass.
- Mutations in `GET` are a CSRF lead only if the server accepts form-urlencoded.

## HTTP/3 and downgrade

The image `curl` is curl-impersonate built with ngtcp2/nghttp3; `--http3-only` works.

```sh
curl -sI --http3-only https://<host>/            # direct QUIC
curl -sI https://<host>/ | grep -i alt-svc       # advertises h3
curl -sI --http2-prior-knowledge http://<host>/  # h2c clekudetat
```

- `alt-svc: h3=":443"` means an HTTP/3 front end exists; a WAF rule set applied only
  to TCP/443 is a real gap — test the same path over h3.
- `--http2-prior-knowledge` against a plaintext port finds h2c listeners that the
  HTTP/1.1 health check misses.
- `--http3-only` fails hard when QUIC is filtered; `--http3` is the fallback form.
- Record the negotiated `http_version` (`-w '%{http_version}'`) with every probe.

## Smoke path

```sh
websocat -v --protocol graphql-ws wss://<host>/<path>
grpcurl -plaintext <host>:<port> list
curl -sI --http3-only https://<host>/
```
