# cmd/kudeta main: behavior spec

Startup/shutdown orchestration only.

- Flags: `-addr` (default `:8787`), `-data` (default data dir under BaseDir), `-proxy` (default `127.0.0.1:8788`, empty disables).
- Sets `server.BuildVersion = version`, starts the log capture, logs the resolved config path (found vs missing), and installs a signal context for INT/TERM.
- A separate cancel-cause context is derived from Background and cancelled with `agent.AbortShutdown` when the signal fires, so in-flight agents keep a diagnostic reason.
- Opens the manager, resolves the skill dir absolute, builds the server and HTTP server (10s header timeout), logs `Kudeta <version> backend listening`, serves until the context ends, then shuts down within 5s and exits 0.
- Banner prints app name, version, OS/arch, Go version and listen address.