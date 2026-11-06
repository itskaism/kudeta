// SPDX-License-Identifier: AGPL-3.0-or-later
// Catalog coverage for console log templates and translated API errors.

package server

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode"

	"github.com/itskaism/kudeta/config"
)

// logTTemplates collects every Korean literal passed to logT from the non-test
// sources in this package. The argument of a call site may be computed; in that
// case every Hangul literal it contains counts, and a call site without one is
// reported.
func logTTemplates(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var keys []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", f, err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 1 {
				return true
			}
			if id, ok := call.Fun.(*ast.Ident); !ok || id.Name != "logT" {
				return true
			}
			found := 0
			ast.Inspect(call.Args[0], func(n ast.Node) bool {
				lit, ok := n.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				s, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatalf("%s: %v", fset.Position(lit.Pos()), err)
				}
				if strings.IndexFunc(s, func(r rune) bool { return unicode.Is(unicode.Hangul, r) }) >= 0 {
					keys = append(keys, s)
					found++
				}
				return true
			})
			if found == 0 {
				t.Errorf("%s: no Korean template literal found in logT argument", fset.Position(call.Pos()))
			}
			return true
		})
	}
	return keys
}

// authErrorMessages collects the string values of the authErr* constants in
// auth.go.
func authErrorMessages(t *testing.T) []string {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "auth.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var msgs []string
	for _, decl := range file.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			continue
		}
		for _, spec := range gd.Specs {
			vs := spec.(*ast.ValueSpec)
			for i, name := range vs.Names {
				if !strings.HasPrefix(name.Name, "authErr") || i >= len(vs.Values) {
					continue
				}
				if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
					s, _ := strconv.Unquote(lit.Value)
					msgs = append(msgs, s)
				}
			}
		}
	}
	return msgs
}

// TestLogTTemplatesHaveTranslations pins that every logT("…") template in this
// package has an en/zh/es entry in the config log catalog. config.T falls back to
// the Korean source on a miss, so a key that drifts by a single character would
// otherwise ship Korean console logs to non-Korean operators unnoticed.
func TestLogTTemplatesHaveTranslations(t *testing.T) {
	keys := logTTemplates(t)
	if len(keys) == 0 {
		t.Fatal("found no logT call sites; the scan is broken")
	}
	for _, lang := range []string{"en", "zh", "es"} {
		t.Run(lang, func(t *testing.T) {
			t.Setenv("KUDETA_LANG", lang)
			for _, k := range keys {
				if config.T(k) == k {
					t.Errorf("logT template has no %s translation: %q", lang, k)
				}
			}
		})
	}
}

// TestErrCatalogFormatVerbsMatch pins that translated API error templates keep
// the Korean template's format verbs in order. trMsg wraps the template before
// fmt.Sprintf/Errorf fills it, so a mismatch would garble the response.
func TestErrCatalogFormatVerbsMatch(t *testing.T) {
	verbs := regexp.MustCompile(`%[-+# 0-9.]*[a-zA-Z%]`)
	for ko, tr := range errCatalog {
		want := strings.Join(verbs.FindAllString(ko, -1), " ")
		for lang, v := range tr {
			if got := strings.Join(verbs.FindAllString(v, -1), " "); got != want {
				t.Errorf("errCatalog[%q][%s] verbs = %q, want %q", ko, lang, got, want)
			}
		}
	}
}

// TestAuthErrorsTranslated pins that every authErr* message returned by the auth
// endpoints has an en/zh/es translation, so a non-Korean user failing a login or
// the first-run setup reads the error in the chosen language.
func TestAuthErrorsTranslated(t *testing.T) {
	t.Cleanup(func() { config.CurrentLanguage = nil })
	msgs := authErrorMessages(t)
	if len(msgs) == 0 {
		t.Fatal("found no authErr constants; the scan is broken")
	}
	for _, lang := range []string{"en", "zh", "es"} {
		t.Run(lang, func(t *testing.T) {
			config.CurrentLanguage = func() string { return lang }
			for _, m := range msgs {
				if trMsg(m) == m {
					t.Errorf("auth error has no %s translation: %q", lang, m)
				}
			}
		})
	}
}
