// SPDX-License-Identifier: AGPL-3.0-or-later
import type { ResolvedThemeMode, ThemeMode } from "./theme";

export function resolveThemeMode(mode: ThemeMode): ResolvedThemeMode {
  if (mode === "system") {
    return window.matchMedia?.("(prefers-color-scheme: dark)")?.matches ? "dark" : "light";
  }
  return mode === "dark" ? "dark" : "light";
}

// Applies the mode to the document. Transitions are suspended for one frame so
// switching themes does not animate every colour at once.
export function applyThemeMode(mode: ThemeMode): ResolvedThemeMode {
  const resolved = resolveThemeMode(mode);
  const root = document.documentElement;
  root.setAttribute("data-theme-mode", mode);
  root.classList.add("disable-transitions");
  root.classList.toggle("dark", resolved === "dark");
  root.style.colorScheme = resolved;
  requestAnimationFrame(() => root.classList.remove("disable-transitions"));
  return resolved;
}

export function applyThemePreset(value: string) {
  document.documentElement.setAttribute("data-theme-preset", value);
}

export function subscribeToSystemTheme(onChange: (mode: ResolvedThemeMode) => void): () => void {
  if (typeof window === "undefined") return () => undefined;
  const media = window.matchMedia?.("(prefers-color-scheme: dark)");
  if (!media) return () => undefined;

  const listener = (event: MediaQueryListEvent) => onChange(event.matches ? "dark" : "light");
  media.addEventListener("change", listener);
  return () => media.removeEventListener("change", listener);
}
