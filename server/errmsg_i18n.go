// SPDX-License-Identifier: AGPL-3.0-or-later
// Output-language resolution plus the Korean→translation lookup behind every localized API error.

package server

import "github.com/itskaism/kudeta/config"

// Server-side API messages are authored in Korean: writeErr bodies and a few
// writeJSON error fields carry Korean constants or literals. errCatalog
// (errmsg_catalog.go) keys those exact strings and holds en/zh/es/ja values.
// Korean is the key itself, so it is absent from the value maps; a missing key,
// an empty translation, or an active language of ko all fall back to the input.
//
// Format templates are translated before they are filled: callers hand the bare
// template to trMsg and pass the result to fmt, which is why every catalog entry
// has to repeat the source's verbs in the same order.

// trMsg localizes one Korean API message. It returns the input untouched when
// the catalog has no match, the active language has no non-empty value, or the
// user is on Korean. The active language is read on each call, so a settings
// change applies immediately.
func trMsg(ko string) string {
	if m, ok := errCatalog[ko]; ok {
		if v, ok2 := m[config.ActiveLanguage()]; ok2 && v != "" {
			return v
		}
	}
	return ko
}

// logT localizes a console log template, delegating to config.T so call sites do
// not have to import config themselves.
func logT(ko string) string { return config.T(ko) }

// loadOutputLanguage reads the output language from the authoritative sources:
// the stored setting first, then config.Language() in its own order (KUDETA_LANG,
// config file, ko). It touches the database and the config file, so call it only
// to fill the cache.
func (s *Server) loadOutputLanguage() string {
	if s.m != nil && s.m.pg != nil {
		if v, ok, _ := s.m.pg.GetSetting(settingOutputLanguage); ok {
			if nv := config.NormalizeLanguage(v); nv != "" {
				return nv
			}
		}
	}
	return config.Language()
}

// outputLanguage returns the cached language, resolving it the first time it is
// needed.
func (s *Server) outputLanguage() string {
	if v, ok := s.outputLang.Load().(string); ok && v != "" {
		return v
	}
	v := s.loadOutputLanguage()
	s.outputLang.Store(v)
	return v
}
