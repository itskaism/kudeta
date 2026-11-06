// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import { createContext, useContext, useEffect, useRef, useState } from "react";

import { type StoreApi, useStore } from "zustand";

import { type FontKey, fontRegistry } from "@/lib/fonts/registry";
import {
  CONTENT_LAYOUT_VALUES,
  NAVBAR_STYLE_VALUES,
  SIDEBAR_COLLAPSIBLE_VALUES,
  SIDEBAR_VARIANT_VALUES,
} from "@/lib/preferences/layout";
import { THEME_MODE_VALUES, THEME_PRESET_VALUES } from "@/lib/preferences/theme";
import { applyThemeMode, subscribeToSystemTheme } from "@/lib/preferences/theme-utils";

import { createPreferencesStore, type PreferencesState } from "./preferences-store";

const PreferencesStoreContext = createContext<StoreApi<PreferencesState> | null>(null);
const FONT_VALUES = Object.keys(fontRegistry) as FontKey[];

function allowedValue<T extends string>(raw: string | null, allowed: readonly T[]): T | undefined {
  return raw && allowed.includes(raw as T) ? (raw as T) : undefined;
}

// The boot script has already put the persisted values on <html>. Reading them
// here keeps the first client render consistent with that pre-hydration state.
function readDomPreferences(): Partial<PreferencesState> {
  const root = document.documentElement;
  const resolvedMode = root.classList.contains("dark") ? "dark" : "light";

  return {
    themeMode: allowedValue(root.getAttribute("data-theme-mode"), THEME_MODE_VALUES) ?? resolvedMode,
    resolvedThemeMode: resolvedMode,
    themePreset: allowedValue(root.getAttribute("data-theme-preset"), THEME_PRESET_VALUES),
    font: allowedValue(root.getAttribute("data-font"), FONT_VALUES),
    contentLayout: allowedValue(root.getAttribute("data-content-layout"), CONTENT_LAYOUT_VALUES),
    navbarStyle: allowedValue(root.getAttribute("data-navbar-style"), NAVBAR_STYLE_VALUES),
    sidebarVariant: allowedValue(root.getAttribute("data-sidebar-variant"), SIDEBAR_VARIANT_VALUES),
    sidebarCollapsible: allowedValue(
      root.getAttribute("data-sidebar-collapsible"),
      SIDEBAR_COLLAPSIBLE_VALUES,
    ),
  };
}

export const PreferencesStoreProvider = ({
  children,
  themeMode,
  themePreset,
  font,
  contentLayout,
  navbarStyle,
}: {
  children: React.ReactNode;
  themeMode: PreferencesState["themeMode"];
  themePreset: PreferencesState["themePreset"];
  font: PreferencesState["font"];
  contentLayout: PreferencesState["contentLayout"];
  navbarStyle: PreferencesState["navbarStyle"];
}) => {
  const [store] = useState<StoreApi<PreferencesState>>(() =>
    createPreferencesStore({ themeMode, themePreset, font, contentLayout, navbarStyle }),
  );
  const bootSnapshot = useRef<Partial<PreferencesState> | null>(null);

  useEffect(() => {
    const domState = readDomPreferences();
    bootSnapshot.current = domState;
    store.setState((prev) => ({ ...prev, ...domState, isSynced: true }));
  }, [store]);

  useEffect(() => {
    let unsubscribeMedia: (() => void) | undefined;

    // Resolve and apply a mode, subscribing to OS changes only while "system".
    const applyFromMode = (mode: PreferencesState["themeMode"]) => {
      unsubscribeMedia?.();
      const resolved = applyThemeMode(mode);
      store.setState((prev) => ({ ...prev, resolvedThemeMode: resolved }));
      if (mode === "system") {
        unsubscribeMedia = subscribeToSystemTheme(() => {
          const next = applyThemeMode("system");
          store.setState((prev) => ({ ...prev, resolvedThemeMode: next }));
        });
      }
    };

    applyFromMode(bootSnapshot.current?.themeMode ?? store.getState().themeMode);
    const unsubscribeStore = store.subscribe((state, previous) => {
      if (state.themeMode !== previous.themeMode) applyFromMode(state.themeMode);
    });

    return () => {
      unsubscribeMedia?.();
      unsubscribeStore();
    };
  }, [store]);

  return <PreferencesStoreContext.Provider value={store}>{children}</PreferencesStoreContext.Provider>;
};

export const usePreferencesStore = <T,>(selector: (state: PreferencesState) => T): T => {
  const store = useContext(PreferencesStoreContext);
  if (!store) throw new Error("Missing PreferencesStoreProvider");
  return useStore(store, selector);
};
