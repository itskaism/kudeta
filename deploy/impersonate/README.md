# impersonate

In-stack MITM CONNECT proxy that gives every proxied tool a **Chrome 133**
ClientHello and Chrome HTTP/2 fingerprint. nuclei, httpx, ffuf, sqlmap and
curl otherwise each announce themselves with their own TLS stack (Go's
crypto/tls, Python's OpenSSL bindings, curl's own) and get classified as
automation before a single request is parsed.

```
tool ──HTTPS_PROXY──► impersonate ──uTLS HelloChrome_133──► target
       (plain CONNECT)   │  MITM leaf from local CA
                         │  header order + Chrome h2 SETTINGS
```

Upstream is [ytkoka/impersonate-proxy](https://github.com/ytkoka/impersonate-proxy)
(MIT), pinned to commit `cfd1df7c14d023de265c16a559e579aa059e65a1`. The
Dockerfile fetches and hash-checks that exact commit; `main` can never drift in.

## Build

The image builds from this directory alone (no repo files needed):

```sh
docker build -t kudeta-impersonate:local deploy/impersonate
```

Bumping the pin: set `SRC_SHA` to the new full SHA, re-read
`config.yaml` against upstream's `config.yaml` (preset names and curve names
change between uTLS releases), then rebuild and repeat the verification below.

## Run in the stack

```sh
docker compose -f docker-compose.yml -f deploy/impersonate/compose.snippet.yml up -d
```

The service is reachable at `http://impersonate:8080` on the `app-internal`
network. It publishes no host port. `app-internal` is `internal: true`, so any
service joined to it has exactly one way out: this proxy. Add consumers there
and nowhere else:

```yaml
services:
  kudeta:
    networks: [app-internal, default]
    environment:
      HTTPS_PROXY: http://impersonate:8080
      SSL_CERT_FILE: /etc/impersonate/ca.crt
    volumes:
      - impersonate-ca:/etc/impersonate:ro
```

Both networks are needed on a consumer only if that service also talks to
`postgres`; a pure recon sidecar needs only `app-internal`.

### Export the CA once, then trust it

The CA is generated on first start and kept in the `impersonate-ca` volume.
It survives rebuilds and container recreation; export it to every client
image or host that will use the proxy:

```sh
docker compose cp impersonate:/data/ca.crt ./impersonate-ca.crt
```

Then, per tool:

| client | what to set |
|---|---|
| Go tools (nuclei, httpx, ffuf, curl) | `HTTPS_PROXY=http://impersonate:8080` and `SSL_CERT_FILE=/path/to/impersonate-ca.crt`; curl ignores `SSL_CERT_FILE`, give it `CURL_CA_BUNDLE` or `--cacert` |
| curl, one-shot | `curl -x http://impersonate:8080 --cacert impersonate-ca.crt https://target` |
| sqlmap (Python `requests`) | `HTTPS_PROXY=...` plus `REQUESTS_CA_BUNDLE=/path/to/impersonate-ca.crt` |
| system-wide in an image | copy to `/usr/local/share/ca-certificates/` and `update-ca-certificates` |

`HTTPS_PROXY` alone is not enough: the proxy **terminates** TLS, so a client
that does not trust the CA fails with `certificate signed by unknown authority`.
Trust is per-client and deliberately not installed globally.

Not every tool reads the environment. ProjectDiscovery's httpx/nuclei ignore
`HTTPS_PROXY` here and need the flag — always pass it explicitly:

```sh
httpx -u https://target -proxy http://impersonate:8080
nuclei -u https://target -proxy http://impersonate:8080
ffuf -u https://target/FUZZ -x http://impersonate:8080
sqlmap -u https://target/?id=1 --proxy=http://impersonate:8080
nmap -sT -Pn -p 443 --proxies http://impersonate:8080 target
```

### nmap does not validate the CA

`nmap -sT` only completes a TCP handshake through the CONNECT tunnel; it never
verifies a certificate, so it needs no CA and no trust setup at all:

```sh
nmap -sT -Pn -p 443,8443 --proxies http://impersonate:8080 target
```

Verified: port 443 reports `open`. `-sV` and the `ssl-*` NSE scripts do **not**
work through `--proxies` (their script sockets bypass the relay and the port
comes back `tcpwrapped`); point version detection at the origin directly if you
need it. Either way nmap never presents a TLS identity of its own — whatever the
origin observes is the proxy's Chrome hello, never nmap's.

## Verify (acceptance evidence)

```sh
docker run -d --name imp -p 127.0.0.1:18080:8080 -v imp-ca:/data kudeta-impersonate:local
docker cp imp:/data/ca.crt ./impersonate-ca.crt
curl -sS -x http://127.0.0.1:18080 --cacert ./impersonate-ca.crt \
  https://tls.peet.ws/api/all
```

Observed with this image (2026-11-01, preset `chrome` = uTLS `HelloChrome_133`):

```
ja4        t13d1516h2_8daaf6152771_d8a2da3f94cd
ja3 hash   bead515548cd23859a53852bc82c0289
groups     TLS_GREASE (0x4a4a), X25519MLKEM768 (4588), X25519 (29), P-256 (23), P-384 (24)
key_share  GREASE, X25519MLKEM768 (first real share), X25519
akamai h2  1:65536;2:0;4:6291456;6:262144|15663105|0|m,a,s,p
ALPN       h2
```

Vanilla curl to the same endpoint for contrast:
`t13d3112h2_e8f1e7e78f70_b26ce05bbdd6`, groups without any MLKEM entry, and
h2 `3:100;4:10485760;2:0|1048510465|0|m,s,a,p`.

`X25519MLKEM768` in the key share is the post-quantum marker: a current Chrome
offers it and any stack limited to classical X25519 does not. If that string is
missing after a pin bump, the preset regressed — do not ship it.

httpx through the proxy reports the same `t13d1516h2_…_d8a2da3f94cd` with
`-proxy http://…` plus `SSL_CERT_FILE`, confirming the rewrite is not
curl-specific.

## Behaviour

- **CONNECT only, pass-through path.** Each CONNECT opens a fresh origin
  connection; absolute-URI `http://` requests (`curl -x … http://…`) are
  forwarded the same way. Header rewrite and h2 framing happen in flight.
- **No caching.** There is no response store and no connection pool to the
  origin, so a 302, `Set-Cookie` or `Vary` never gets served from the proxy;
  every request reaches the target and sees the shared-egress IP.
- **Leaf certs are cached in memory** per host for the process lifetime, not on
  disk. Restarting re-signs.
- **One preset per instance.** `config.yaml` uses `preset: chrome`; every
  caller through the instance shares it. Run a second instance with a
  different `preset` if you need mixed identities.
- **Mgmt API** on `:8081` (compose-network only, unauthenticated) can flip
  preset/upstream at runtime: `GET /api/config`, `POST /api/config`. Changes
  apply to new connections only.

## Knobs in `config.yaml`

The container runs as uid 65532, and the compose fragment bind-mounts this file,
so keep it world-readable (`0644`) — a copy created under `umask 077` makes
startup fail with `load config: permission denied`. The image already carries
the config baked in, so the mount is only needed to change knobs without a
rebuild.

Every field is commented in place. The load-bearing ones: `preset: chrome`
sets the hello, `header_order` fixes Chrome's send order, `add_headers`
supplies the `sec-ch-ua*`/`Sec-Fetch-*` fields a browser always sends,
`http2.settings`/`window_update`/`pseudo_header_order` reproduce Chrome's h2
fingerprint, and `remove_headers` strips tool tells.

The fixed `user_agent` is `Chrome/133.0.0.0` on purpose: `auto` resolves to a
Chrome/131 string, which contradicts the 133 hello.

`upstream.enabled` is off. Enabling it changes the exit IP, not the
fingerprint — but only tunnel protocols (socks5/socks5h/http CONNECT) qualify;
anything that terminates TLS would strip the ClientHello.

## Limits

- Certificate-pinning targets see a leaf from this CA and reject it. Only
  in-path tooling benefits.
- HTTP/3/QUIC is not carried by the CONNECT tunnel. A client that obeys an
  `Alt-Svc: h3` and switches to UDP leaves the proxy (and its IP) for those
  requests; the fingerprint evidence above is TLS-over-TCP/h2 only.
- Non-HTTP protocols inside CONNECT (SMTP, gRPC) still tunnel, but only HTTP
  gets header rewrite and h2 framing.
- Proxy-unaware binaries (`ping`, raw sockets) need `proxychains` or a TUN
  wrapper. `nmap -sS` cannot use `--proxies`; only `-sT` can.
- The mgmt API has no authentication. Do not publish `:8081`.

## Rotate / tear down

```sh
# down, so nothing holds the volume, then drop it to force a new CA
docker compose -f docker-compose.yml -f deploy/impersonate/compose.snippet.yml down
docker volume rm <project>_impersonate-ca
```

`down` keeps the volume. A rotated CA invalidates every client that still has
the old copy.
