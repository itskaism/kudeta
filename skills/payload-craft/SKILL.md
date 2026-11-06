---
name: payload-craft
description: Invoke before building a loader, stager or implant payload for Windows/Linux.
---

# Payload craft (2026 state)

Baseline from `docs/research/edr-payload-2026.md`; read it before deviating.

## Choose the shape

| Need | Shape |
|---|---|
| Run a DLL with no `MZ` on the wire | **sRDI** (`/opt/srdi`, encoder built into the image from source) |
| .NET assembly under a loader | **Donut** (`.NET` only; stub is YARA-signatured, recompile) |
| Tiny static EXE, no Rich header | mingw: `x86_64-w64-mingw32-gcc -Os -s -static` |
| Position-independent blob | `nasm -f bin` stub + raw |
| Shellcode-only loader | skip AMSI theatre — no script/.NET means AMSI never runs |

## Rules

1. **No UPX** on anything Defender will see; use `-Os -s` and strip imports instead.
2. **Module stomping > stand-alone RWX.** A private RWX region is the cheapest memory
   scan signal.
3. **AMSI**: only for script/.NET. Patchless HWBP on `amsi!AmsiScanBuffer` via
   `NtContinue` + TLS callback; never the entry-point `ret` patch (Defender checks the
   entry byte and kills the process).
4. **Sleep**: plain Ekko is signatured. Pair heap encryption with call-stack spoofing;
   if time is short, accept the risk and say so in the fact.
5. **Signing**: self-signed Authenticode is cosmetic (chain fails) — do it for metadata,
   not trust.
6. Record: build command, sha256, size, import count, and what the loader writes to disk.
   An unreproducible payload is a rumour.

## Build and record

```sh
x86_64-w64-mingw32-gcc -Os -s -static -o implant.exe implant.c
x86_64-w64-mingw32-objdump -p implant.exe | grep -c 'DLL Name'
stat -c 'size=%s' implant.exe | tee implant.size
sha256sum implant.exe | tee implant.sha256
```

The hash and size go into the fact **before** the payload is served; `sha256sum -c
implant.sha256` is what proves the served file is the built one. Signing needs
`osslsigncode`, which is **external** (`apt-get install osslsigncode`): sign, then verify.

```sh
osslsigncode sign -certs signer.crt -key signer.key -in implant.exe -out implant.signed.exe
osslsigncode verify -in implant.signed.exe
```

## Wine smoke test

Wine is the only local execution proof for a Windows PE. It proves the file links,
loads and its userland logic starts; it proves nothing about Defender or EDR.

```sh
export WINEPREFIX=/tmp/wine-$(basename "$PWD")   # isolated prefix, no operator state
WINEDEBUG=-all timeout 30 wine implant.exe; echo "exit=$?"
wineserver -k
```

- A clean first run on a new prefix takes ~20 s; do not take that for the payload.
- A GUI payload needs a display, which the container lacks: pass `-mwindows` only if
  you accept a headless no-op, or run it under `xvfb-run` (external).
- `exit=53`/`0xc0000135` is a missing DLL, not a payload success — check
  `objdump -p | grep 'DLL Name'` and rebuild `-static`.
- Print-and-exit payloads are the good smoke test; network callbacks need the proxy
  path and belong in the pivot skill.
- A wine pass does not replace a Windows host run; state which one the fact used.

## Commands

```sh
# sRDI a DLL -> shellcode
python3 /opt/srdi/lib/Python/EncodeBlobs.py payload.dll > payload.bin
# Donut an assembly
donut -f payload.exe -o payload.bin
# static PE
x86_64-w64-mingw32-gcc -Os -s -static -o implant.exe implant.c
```

On-disk `ld.so.preload` persistence for Linux is in the pivot skill; memfd exec is the
fileless equivalent and is logged by Elastic 9.4+ — expect it to be seen.

Windows host-side triage binaries are staged in `/opt/windows-tools`
(`winPEASx64.exe`, `Rubeus.exe`, `SharpHound.exe`, `Seatbelt.exe`) and run under
`wine /opt/windows-tools/<name>` for a syntax check before upload.

## Smoke path

```sh
x86_64-w64-mingw32-gcc -Os -s -static -o implant.exe implant.c
sha256sum implant.exe && stat -c 'size=%s' implant.exe
WINEPREFIX=/tmp/wine-smoke WINEDEBUG=-all timeout 30 wine implant.exe; echo "exit=$?"
```
