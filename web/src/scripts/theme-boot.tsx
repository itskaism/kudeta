// SPDX-License-Identifier: AGPL-3.0-or-later

/**
 * Pre-hydration preference boot.
 *
 * Emits a blocking inline script for `<head>` that applies the persisted
 * theme mode/preset, font and layout attributes before first paint. Values
 * come from cookies or localStorage according to PREFERENCE_PERSISTENCE, fall
 * back to PREFERENCE_DEFAULTS and are validated before being written.
 */

import { PREFERENCE_DEFAULTS, PREFERENCE_PERSISTENCE } from "@/lib/preferences/preferences-config";

const KEYS = [
  "theme_mode",
  "theme_preset",
  "font",
  "content_layout",
  "navbar_style",
  "sidebar_variant",
  "sidebar_collapsible",
] as const;

type PreferenceKey = (typeof KEYS)[number];

function serializedPreferences(source: Record<PreferenceKey, string>): string {
  return JSON.stringify(Object.fromEntries(KEYS.map((key) => [key, source[key]])));
}

export function ThemeBootScript() {
  const persistence = serializedPreferences(PREFERENCE_PERSISTENCE);
  const defaults = serializedPreferences(PREFERENCE_DEFAULTS);

  const code = `
    (function () {
      try {
        var root = document.documentElement;
        var PERSISTENCE = ${persistence};
        var DEFAULTS = ${defaults};

        function readCookie(name) {
          var match = document.cookie.split("; ").find(function (c) {
            return c.startsWith(name + "=");
          });
          return match ? decodeURIComponent(match.split("=")[1]) : null;
        }

        function readLocal(name) {
          try {
            return window.localStorage.getItem(name);
          } catch (e) {
            return null;
          }
        }

        function readPreference(key, fallback) {
          var mode = PERSISTENCE[key];
          var value = null;

          if (mode === "localStorage") {
            value = readLocal(key);
          }

          if (!value && (mode === "client-cookie" || mode === "server-cookie")) {
            value = readCookie(key);
          }

          if (!value || typeof value !== "string") {
            return fallback;
          }

          return value;
        }

        var rawMode = readPreference("theme_mode", DEFAULTS.theme_mode);
        var rawPreset = readPreference("theme_preset", DEFAULTS.theme_preset);
        var rawFont = readPreference("font", DEFAULTS.font);
        var rawContentLayout = readPreference("content_layout", DEFAULTS.content_layout);
        var rawNavbarStyle = readPreference("navbar_style", DEFAULTS.navbar_style);
        var rawSidebarVariant = readPreference("sidebar_variant", DEFAULTS.sidebar_variant);
        var rawSidebarCollapsible = readPreference("sidebar_collapsible", DEFAULTS.sidebar_collapsible);

        var isValidMode = rawMode === "dark" || rawMode === "light" || rawMode === "system";
        var mode = isValidMode ? rawMode : DEFAULTS.theme_mode;
        var resolvedMode =
          mode === "system" && window.matchMedia
            ? (window.matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light")
            : mode;

        root.classList.toggle("dark", resolvedMode === "dark");
        root.setAttribute("data-theme-mode", mode);
        root.setAttribute("data-theme-preset", rawPreset || DEFAULTS.theme_preset);
        root.setAttribute("data-font", rawFont || DEFAULTS.font);
        root.setAttribute("data-content-layout", rawContentLayout || DEFAULTS.content_layout);
        root.setAttribute("data-navbar-style", rawNavbarStyle || DEFAULTS.navbar_style);
        root.setAttribute("data-sidebar-variant", rawSidebarVariant || DEFAULTS.sidebar_variant);
        root.setAttribute("data-sidebar-collapsible", rawSidebarCollapsible || DEFAULTS.sidebar_collapsible);

        root.style.colorScheme = resolvedMode === "dark" ? "dark" : "light";
      } catch (e) {
        console.warn("ThemeBootScript error:", e);
      }
    })();
  `;

  /* biome-ignore lint/security/noDangerouslySetInnerHtml: required for pre-hydration boot */
  return <script dangerouslySetInnerHTML={{ __html: code }} />;
}
