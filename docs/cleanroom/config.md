# config — clean-room behavior spec

Status: spec written 2026-11-01 from the package's tests and its call sites in
`cmd/kudeta`, `db/`, `server/` and `intercept/`. The implementation is authored
against this document; every exported identifier and signature below is fixed.

## Scope

Bootstrap configuration only: locating and parsing an optional JSON file,
resolving the PostgreSQL DSN, resolving the skill root, resolving the default
output language, and translating a fixed set of operator-facing templates.
Nothing here touches the settings table.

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
    Language string   `json:"language"`
}
```

Unknown fields are ignored. Syntax-invalid JSON yields the zero `Config`;
a type mismatch keeps the fields decoded before it (both errors are swallowed).
A missing or unreadable file yields the zero `Config`.

## Exported surface

```go
var SupportedLanguages []string        // exactly {"en","ko","zh","es","ja"}, in that order
const DefaultLanguage = "en"
func NormalizeLanguage(code string) string
var CurrentLanguage func() string
func ActiveLanguage() string
func Language() string
func BaseDir() string
func Path() string
func Load() Config
func SkillDir() string
func PostgresDSN() (dsn, source string, err error)
func Redact(dsn string) string
```

`Database.buildDSN` stays unexported.

## Language

* `NormalizeLanguage` trims surrounding space, lower-cases, then returns the
  value only when it is one of `SupportedLanguages`; otherwise `""`.
  Case and surrounding whitespace never leak outward.
* `Language` resolves, in order: normalized `KUDETA_LANG`; normalized
  `Load().Language`; `DefaultLanguage`. Only the first valid source is used.
  This is the bootstrap default; a runtime setting is layered above it by the
  server.
* `ActiveLanguage` is for backend display strings. When `CurrentLanguage` is
  wired it returns the normalized hook value if valid, else `"ko"`; an unwired
  hook (nil) also yields `"ko"`. `"ko"` is therefore the deliberate fallback for
  standalone use and for golden tests that assert the Korean source text.
* `CurrentLanguage` is a package variable the server overwrites at startup.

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

1. trimmed `KUDETA_PG_DSN`; the source label is `cfgCatalog["환경 변수 KUDETA_PG_DSN"]`;
2. trimmed `database.dsn` from the file; source label is
   `cfgCatalog["설정 파일 %s (database.dsn)"]` formatted with `Path()`;
3. component fields when at least one of raw `Host`, `DBName`, `User` is
   non-empty; source label is `cfgCatalog["설정 파일 %s (database 필드)"]`
   formatted with `Path()`; the DSN comes from `buildDSN`;
4. otherwise an error built from
   `cfgCatalog["데이터베이스 설정을 찾을 수 없습니다: …"]` formatted with `Path()`.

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

Two package-private catalogs map Korean source templates to `en`, `zh`, `es`
and `ja` texts. `ko` itself is never stored: lookup misses and a resolved
language of `ko` return the Korean source.

* `cfgCatalog` holds the four DSN source/error templates listed above.
* `logCatalog` holds operator console templates. Its keys are hardcoded in
  other packages' `logT("…")` call sites, so they are a compatibility surface:
  all of the following keys must exist with non-empty `en`, `zh` and `es`
  translations, and every translation must keep the source's `fmt` verbs in the
  same order and count.

Keys (Korean source text):

```
[config] 설정 파일: %s
[config] 설정 파일: %s (파일 없음 · 환경 변수 KUDETA_PG_DSN 만 사용)
[config] skill 디렉터리: %s
일시정지됨
재개됨
[auth] JWT 키를 %s 에서 %s 로 이전(탐색 가능한 워크스페이스 밖으로 이동)
[auth] 새 JWT 키를 %s 에 기록
[auth] %s 가 %d자 미만이라 무시합니다. 설정 토큰 방식으로 초기화하세요
[auth] %s 가 %d바이트를 넘어 무시합니다. 설정 토큰 방식으로 초기화하세요
[auth] 비밀번호 상태를 읽지 못해 첫 실행 초기화를 건너뜁니다: %v
[auth] %s 해시 생성 실패: %v
[auth] %s 저장 실패: %v
[auth] 환경 변수 %s 로 관리자 비밀번호를 초기화했습니다(사용자 이름 KUDETA)
[auth] 관리자 비밀번호가 아직 설정되지 않았습니다. 설정 토큰은 환경 변수 %s 값입니다(로그에 출력하지 않음)
[auth] 설정 토큰 생성 실패: %v
[auth] 관리자 비밀번호가 아직 설정되지 않았습니다. 설정 토큰: %s
[auth] 첫 화면(/setup)의 "설정 토큰" 칸에 위 값을 입력하거나 POST /api/auth/init 본문의 setup_token 으로 보내십시오. 이 토큰은 네트워크로 전달되지 않으며 이 콘솔 로그에서만 확인할 수 있습니다
[auth] 경고: 관리자 비밀번호가 아직 설정되지 않았는데 서버가 %q 에 바인딩되어 다른 호스트에서도 접속할 수 있습니다. 설정 토큰 없이는 초기화할 수 없지만, 초기 설정을 마칠 때까지 이 포트를 외부 네트워크에 노출하지 마십시오(기본값 127.0.0.1:8787)
[auth] 초기 설정 거부: 설정 토큰 불일치 (client=%s)
[auth] 관리자 비밀번호를 초기화했습니다 (client=%s)
[auth] 비밀번호 변경 거부: 현재 비밀번호 불일치 (client=%s)
[auth] 관리자 비밀번호를 변경했습니다. 기존 세션은 모두 무효화됩니다 (client=%s)
[auth] 로그인 실패 (client=%s)
[notify] 백그라운드 알림 전송 루프가 %s 로 꺼졌습니다(테스트 전용) — 취약점 IM 알림이 전송되지 않습니다
[mcp] %s 에서 도구 %d개를 발견해 캐시했습니다
[mcp] 시작 시 자동 발견: 목록을 읽지 못했습니다: %v
[mcp] 시작 시 %s 자동 발견에 실패했습니다: %v
[tools] orchestration/platform 도구 스키마를 코드 기본값으로 새로고침(1회성)
[reporter] 「%s」 agent + finding 트리거 사전 구성
[custom-tool] python 인터프리터 자동 감지: %s
[pg] 데이터베이스 설정 출처: %s
[mcp] browser MCP 캡처 프록시 연결: %s (CA %s)
[mcp] browser MCP 캡처 프록시 설정 제거
```

Public lookup:

```go
func T(ko string) string
```

`T` and the private `trCfg` look the key up, resolve `Language()`, and return the
translation when present and non-empty; otherwise the Korean source. Callers
format the returned template (`log.Printf(config.T(ko), args...)`), or pass it
to `fmt.Sprintf`/`fmt.Errorf` for `trCfg`.

Runtime selection is therefore bootstrap-only (`KUDETA_LANG` > file > `en`), not
`ActiveLanguage`; the settings table is unreadable before the DB connects.

## Invariants

* Precedence is always env > file > default; a present-but-empty env value is
  ignored.
* No secrets are invented: `PostgresDSN` errors instead of guessing.
* Redaction never unmasks and never drops the rest of the DSN.
* Catalog lookups are pure and allocation-free on a miss.
* `Load` never returns an error and never panics on malformed input.
