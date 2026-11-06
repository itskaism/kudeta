// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"regexp"
	"strings"
	"testing"
	"unicode"
)

func hasHangul(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return unicode.Is(unicode.Hangul, r) }) >= 0
}

func hasHan(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return r >= 0x4e00 && r <= 0x9fff }) >= 0
}

func hasHanOrLatin(s string) bool {
	return hasHan(s) || strings.IndexFunc(s, func(r rune) bool { return r < unicode.MaxASCII && unicode.IsLetter(r) }) >= 0
}

// TestTCatalogKeys keeps every console template required by other packages
// present, translated into each non-Korean language, and free of Chinese
// leftovers in the Korean source.
func TestTCatalogKeys(t *testing.T) {
	keys := []string{
		"[config] 설정 파일: %s",
		"[config] 설정 파일: %s (파일 없음 · 환경 변수 KUDETA_PG_DSN 만 사용)",
		"[config] skill 디렉터리: %s",
		"일시정지됨", "재개됨",
		"[auth] JWT 키를 %s 에서 %s 로 이전(탐색 가능한 워크스페이스 밖으로 이동)",
		"[auth] 새 JWT 키를 %s 에 기록",
		"[auth] %s 가 %d자 미만이라 무시합니다. 설정 토큰 방식으로 초기화하세요",
		"[auth] %s 가 %d바이트를 넘어 무시합니다. 설정 토큰 방식으로 초기화하세요",
		"[auth] 비밀번호 상태를 읽지 못해 첫 실행 초기화를 건너뜁니다: %v",
		"[auth] %s 해시 생성 실패: %v",
		"[auth] %s 저장 실패: %v",
		"[auth] 환경 변수 %s 로 관리자 비밀번호를 초기화했습니다(사용자 이름 KUDETA)",
		"[auth] 관리자 비밀번호가 아직 설정되지 않았습니다. 설정 토큰은 환경 변수 %s 값입니다(로그에 출력하지 않음)",
		"[auth] 설정 토큰 생성 실패: %v",
		"[auth] 관리자 비밀번호가 아직 설정되지 않았습니다. 설정 토큰: %s",
		`[auth] 첫 화면(/setup)의 "설정 토큰" 칸에 위 값을 입력하거나 POST /api/auth/init 본문의 setup_token 으로 보내십시오. 이 토큰은 네트워크로 전달되지 않으며 이 콘솔 로그에서만 확인할 수 있습니다`,
		`[auth] 경고: 관리자 비밀번호가 아직 설정되지 않았는데 서버가 %q 에 바인딩되어 다른 호스트에서도 접속할 수 있습니다. 설정 토큰 없이는 초기화할 수 없지만, 초기 설정을 마칠 때까지 이 포트를 외부 네트워크에 노출하지 마십시오(기본값 127.0.0.1:8787)`,
		"[auth] 초기 설정 거부: 설정 토큰 불일치 (client=%s)",
		"[auth] 관리자 비밀번호를 초기화했습니다 (client=%s)",
		"[auth] 비밀번호 변경 거부: 현재 비밀번호 불일치 (client=%s)",
		"[auth] 관리자 비밀번호를 변경했습니다. 기존 세션은 모두 무효화됩니다 (client=%s)",
		"[auth] 로그인 실패 (client=%s)",
		"[auth] KUDETA 운영자 계정을 준비하지 못했습니다: %v",
		"[auth] 로그인 실패: 알 수 없는 사용자 이름 %q (client=%s)",
		"[auth] 로그인 거부: 비활성화된 계정 %q (client=%s)",
		"[auth] 운영자 %q 생성 (role=%s)",
		"[auth] 운영자 %q 삭제",
		"[auth] 운영자 %q 비밀번호 재설정",
		"[auth] %q 운영자의 API token %q 생성 (role=%s)",
		"[notify] 백그라운드 알림 전송 루프가 %s 로 꺼졌습니다(테스트 전용) — 취약점 IM 알림이 전송되지 않습니다",
		"[mcp] %s 에서 도구 %d개를 발견해 캐시했습니다",
		"[mcp] 시작 시 자동 발견: 목록을 읽지 못했습니다: %v",
		"[mcp] 시작 시 %s 자동 발견에 실패했습니다: %v",
		"[tools] orchestration/platform 도구 스키마를 코드 기본값으로 새로고침(1회성)",
		"[reporter] 「%s」 agent + finding 트리거 사전 구성",
		"[custom-tool] python 인터프리터 자동 감지: %s",
		"[pg] 데이터베이스 설정 출처: %s",
		"[mcp] browser MCP 캡처 프록시 연결: %s (CA %s)",
		"[mcp] browser MCP 캡처 프록시 설정 제거",
	}
	t.Setenv("KUDETA_LANG", "en")
	for _, key := range keys {
		tr, ok := logCatalog[key]
		if !ok {
			t.Errorf("missing catalog key: %q", key)
			continue
		}
		for _, lang := range []string{"en", "zh", "es", "ja"} {
			if tr[lang] == "" {
				t.Errorf("missing %s translation for %q", lang, key)
			}
		}
		if hasHan(key) {
			t.Errorf("Korean key contains a Han ideograph: %q", key)
		}
		if got := T(key); got == key {
			t.Errorf("T(%q) did not translate at the en default", key)
		}
	}
}

func TestTAndTrCfgLanguageSwitch(t *testing.T) {
	dsnFixture(t, `{}`)
	t.Setenv("KUDETA_PG_DSN", "")
	const ko = "환경 변수 KUDETA_PG_DSN"

	for lang, want := range map[string]string{
		"ko": ko,
		"en": "environment variable KUDETA_PG_DSN",
		"zh": "环境变量 KUDETA_PG_DSN",
		"es": "variable de entorno KUDETA_PG_DSN",
		"ja": "環境変数 KUDETA_PG_DSN",
		"fr": "environment variable KUDETA_PG_DSN", // unsupported → default en
		"":   "environment variable KUDETA_PG_DSN",
	} {
		t.Setenv("KUDETA_LANG", lang)
		if got := trCfg(ko); got != want {
			t.Errorf("%q: trCfg = %q, want %q", lang, got, want)
		}
	}
	if got := trCfg("not in catalog"); got != "not in catalog" {
		t.Errorf("unknown key = %q", got)
	}
}

// TestCatalogVerbOrder protects fmt argument alignment: every translation must
// repeat the source's verbs, in order.
func TestCatalogVerbOrder(t *testing.T) {
	verbs := regexp.MustCompile(`%[-+# 0-9.]*[a-zA-Z%]`)
	for name, catalog := range map[string]map[string]map[string]string{"cfgCatalog": cfgCatalog, "logCatalog": logCatalog} {
		for source, translations := range catalog {
			want := strings.Join(verbs.FindAllString(source, -1), " ")
			for lang, text := range translations {
				if got := strings.Join(verbs.FindAllString(text, -1), " "); got != want {
					t.Errorf("%s[%q][%s] verbs %q, want %q", name, source, lang, got, want)
				}
			}
		}
	}
}

func TestCatalogTranslationsKeepIdentifiers(t *testing.T) {
	// Actionable identifiers must survive translation untouched.
	for source, translations := range logCatalog {
		for _, id := range []string{"KUDETA_PG_DSN", "client=%s", "setup_token", "KUDETA"} {
			if !strings.Contains(source, strings.Split(id, "=")[0]) {
				continue
			}
			for lang, text := range translations {
				if !strings.Contains(text, id) {
					t.Errorf("%q [%s] dropped %q: %q", source, lang, id, text)
				}
			}
		}
	}
}
