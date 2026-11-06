# server custom tools — spec (clean-room)

Behavior contract for `server/customtool.go`: the user-defined tool CRUD
endpoints, the dry-run endpoint and the three executors (command, Python script,
HTTP). Authored from the pinned tests and call sites (`orchestration.go`,
`platform_tools.go`, `server.go`). Identifiers named here are used across files
and keep their shape.

## What a custom tool is

A `tools` row with `system=false`. `kind` selects the executor:

- `command` — a shell command template, run through the shared Bash low level;
- `script` — Python source, run by the configured interpreter;
- `http` — one native request;
- `shell` — an environment declaration only; never callable.

An empty schema becomes the thin `{args:string}` shape so `{args}` can be
interpolated. HTTP needs named placeholders, so it requires at least one schema
property.

Tool keys follow the agent-key rule (`reToolKey`, shared with
`platform_tools.go`): start with a lowercase ASCII letter, then lowercase
letters, digits or underscores.

## Request shape

`customToolReq{key, description, schema, agents, enabled, kind, exec, deferred}`
decodes the create/update body. `testToolReq{kind, exec, params}` decodes the
dry run.

## CRUD handlers

All four go through `s.pg(w)` and return its 503 untouched. Error text is the
localized `errCustomTool*` constants.

- Create: decode (400 on failure), trim the key, validate it against
  `reToolKey` (400 `errCustomToolKeyFormat`), validate the kind (400
  `errCustomToolKindInvalid`), require HTTP schema properties (400
  `errCustomToolHTTPSchemaRequired`), reject an existing key — built-in or
  custom — with 409 `errCustomToolKeyExists`, then `CreateCustomTool`. Success
  is 200 `{"key":key}`.
- Update: read `{key}`, load the row (500 on error); a missing or `system` row
  is 400 `errCustomToolEditCustomOnly`. Decode and validate kind/schema as
  above, then `UpdateCustomTool` and return `{"ok":true}`.
- Delete: `DeleteCustomTool({key})`, return `{"deleted":key}`.
- Dry run: decode `testToolReq` (400 `errCustomToolBadBody`), nil params become
  an empty map, run under a 10-minute context with `ToolContext{WorkingDir:
  m.dir}`, dispatch by kind. `shell` is 400 `errCustomToolShellNoExec`; unknown
  kinds are 400 `errCustomToolUnknownKindPrefix + kind`. Success returns
  `{"output": result.Flatten(), "is_error": result.IsError}`.

## Kinds

`validCustomKind(k)` accepts command, script, http and shell.
`hasSchemaProps(raw)` is true only for valid JSON whose `properties` is a
non-empty object.

## Python interpreter

`settingPythonInterp = "python_interpreter"`.

- `detectPython()` looks `python3` then `python` up on PATH and returns the
  first absolute hit, else `""`.
- `pythonInterpreter()` prefers the non-empty stored setting, else live
  detection.
- `seedPythonInterpreter()` writes the detected path only when no setting is
  stored.

## Exec specs and timeout

`commandExec{command, timeout_ms}`, `scriptExec{code, timeout_ms}` and
`httpExec{method, url, headers, body, timeout_ms, proxy,
use_recording_proxy}` decode the per-kind exec JSON. `timeoutOr(ms, default)`
uses the default when `ms <= 0`.

## Tool construction

`customTools()` lists every custom row, skips `shell`, and returns one
`actool.CoreTool` per row. `buildCustomTool(t)` normalizes the schema with
`ensureSchema`, unmarshals params (nil becomes empty) and dispatches to the
matching executor; unknown kinds return `actool.Errorf`. Every tool is
auto-allowed and named/keyed by the row key.

`ensureSchema(raw)` passes a schema through when it has properties, otherwise
returns the `{args:string}` shell.

## Dispatch rules

- Rendered command templates are shell-quoted; HTTP templates are literal.
  `renderTemplate(tmpl, params, quote)` replaces every `{name}`. Scalars render
  as text (integral floats without a decimal), arrays/objects as compact JSON.
  `identity` is the literal quoting function; `shellQuote` single-quotes and
  escapes embedded quotes as `'\\''`.
- `runCommandTool`: empty/blank command → `actool.Errorf`; otherwise render and
  call `actool.NewBash().Call` with the rendered command. A positive timeout
  bounds the context.
- `runScriptTool`: blank code → error; no interpreter → error naming the system
  setting. The working dir is the tool context's, else the manager dir; session
  env comes from the tool context. It returns captured text on success and
  `actool.Errorf` on failure.
- `execPython`: ensure `<workdir>/.tools`, write the code to a `key-*.py` temp
  file there, remove it afterwards, run the interpreter in the work dir with
  `os.Environ()` plus the session env plus `TOOL_<UPPER(name)>` for every scalar
  param, and send the compact param JSON on stdin. The result is combined
  output, annotated with a timeout or exit note. A non-zero exit is not an
  error by itself.
- `runHTTPTool`: method uppercases and defaults to GET; URL/body/headers render
  literally. A positive timeout bounds the context and the client. A recording
  proxy selection prefers the manager's proxy address and CA; otherwise the
  spec proxy is parsed and the request is direct on failure to parse. The body
  is read up to 1 MiB and returned as `{"status":code,"body":text}` through
  `actool.Capture`.
- `httpProxyTransport` returns nil for direct, a proxy transport for a valid
  URL, and installs the recording CA pool when the recording proxy is selected.

## Error semantics

Executor validation problems are `actool.Result` errors, not Go errors: handler
dry runs still answer 200 with the error text. CRUD validation failures use
`writeErr` with the statuses above.

## Invariants

- A built-in row is never editable.
- An HTTP tool can never be saved without named parameters.
- A command value can never break out of its single quotes.
- Script parameters are reachable both on stdin and as scalar env vars.
- Oversized HTTP bodies still pass through the shared capture valve.
