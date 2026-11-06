# config: behavior spec

Status: spec written 2026-11-01 from the package's tests and its call sites in
`cmd/kudeta`, `db/`, `server/` and `intercept/`. The implementation is authored
against this document; every exported identifier and signature below is fixed.

## Scope

Bootstrap configuration only: locating and parsing an optional JSON file,
resolving the PostgreSQL DSN and the skill root, and exposing the fixed display
language. Nothing here touches the settings table.

## File format

`Config` unmarshals from JSON:

```go
type Database struct {
    DSN      string `json:"dsn"`
    Host     string `json:"host"`
    Port     int    `json:"port"`
    User     string `json:"user"`
    Password string `json:"password"`
    DBName   string `json:"dbname"`
    SSLMode  string `json:"sslmode"`
}

type Config struct {
    Database Database `json:"database"`
    SkillDir string   `json:"skill_dir"`
}
```

Unknown fields are ignored. Syntax-invalid JSON yields the zero `Config`;
a type mismatch keeps the fields decoded before it (both errors are swallowed).
A missing or unreadable file yields the zero `Config`.

## Exported surface

```go
func BaseDir() string
func Path() string
func Load() Config
func SkillDir() string
func PostgresDSN() (dsn, source string, err error)
func Redact(dsn string) string
```

`Database.buildDSN` stays unexported.

## Language

The product ships one English interface. There is no language selector or
language-resolution API. A legacy `language` JSON field is ignored like any
other unknown configuration field.

## Config path

`Path` picks the first applicable candidate:

1. trimmed `KUDETA_CONFIG`, when non-empty (returned verbatim, existence not
   checked);
2. `<cwd>/config.json`, when it exists;
3. `<BaseDir()>/config.json`, when it exists;
4. `<cwd>/config.json` as the not-found fallback.

If the working directory cannot be read, the executable-directory candidate is
the only one, and is returned.

## Base directory

`BaseDir` is the directory of `os.Executable()`, with symlink resolution left
alone. `"."` is returned when the executable path is unknown, or when the
executable sits in a throwaway `go run` location:

* anywhere under `os.TempDir()` (equal to it, or below it), or
* anywhere whose slash-normalized path contains a `go-build` segment.

The second test catches a cache-hit `go run` binary, which lives in `$GOCACHE`
rather than the temp dir.

## Skill directory

`SkillDir` resolves, in order: trimmed `KUDETA_SKILL_DIR`; trimmed
`Load().SkillDir`; `<BaseDir()>/skills`. The chosen directory is created with
mode `0755`; creation errors are ignored and the path is always returned.

## PostgreSQL DSN

`PostgresDSN` resolves, in order:

1. trimmed `KUDETA_PG_DSN`; the source label is `environment variable KUDETA_PG_DSN`;
2. trimmed `database.dsn` from the file; the source label is
   `config file %s (database.dsn)` formatted with `Path()`;
3. component fields when at least one of raw `Host`, `DBName`, `User` is
   non-empty; the source label is `config file %s (database fields)`
   formatted with `Path()`; the DSN comes from `buildDSN`;
4. otherwise an error naming the environment variable, the file and the accepted
   field sets, formatted with `Path()`.

There is no built-in DSN default. The error text must keep `KUDETA_PG_DSN`,
`database`, `dsn` and `host/user/dbname` verbatim.

`buildDSN` assembles a `postgres` URL:

* host defaults to `127.0.0.1` when empty;
* port defaults to `5432` when zero;
* `sslmode` defaults to `disable` when empty;
* path is `/` + `DBName` (so an empty name still yields `/`);
* userinfo is `user:password` when both are set, `user` alone when only the user
  is set, and omitted entirely when the user is empty (a lone password is
  dropped);
* `sslmode` is URL-encoded as the only query parameter;
* the result is `url.URL.String()`, so user, password and database name are
  percent-escaped as needed.

`Redact` parses the DSN and, when a password is present, replaces it with four
asterisks. Because the result goes through `url.URL.String`, the mask appears
percent-encoded as `%2A%2A%2A%2A`. Unparsable input and DSNs without a password
are returned unchanged.

## Message catalogs

Messages are English literals in their packages; there is no runtime catalog or
translation lookup. An old deployment file may still set `KUDETA_LANG`; it is ignored.

## Invariants

* Precedence for the DSN and skill root is env > file > default; a
  present-but-empty env value is ignored.
* No secrets are invented: `PostgresDSN` errors instead of guessing.
* Redaction never unmasks and never drops the rest of the DSN.
* The language functions are pure and return a constant.
* `Load` never returns an error and never panics on malformed input.