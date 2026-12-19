// SPDX-License-Identifier: AGPL-3.0-or-later
"use client";

import { useEffect } from "react";

import { Settings } from "lucide-react";

import { Button } from "@/components/ui/button";
import { Label } from "@/components/ui/label";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group";
import { type FontKey, fontOptions, normalizeFont } from "@/lib/fonts/registry";
import type { ContentLayout, NavbarStyle, SidebarCollapsible, SidebarVariant } from "@/lib/preferences/layout";
import {
  applyContentLayout,
  applyFont,
  applyNavbarStyle,
  applySidebarCollapsible,
  applySidebarVariant,
} from "@/lib/preferences/layout-utils";
import { PREFERENCE_DEFAULTS } from "@/lib/preferences/preferences-config";
import { persistPreference } from "@/lib/preferences/preferences-storage";
import { THEME_PRESET_OPTIONS, type ThemeMode, type ThemePreset } from "@/lib/preferences/theme";
import { applyThemePreset } from "@/lib/preferences/theme-utils";
import { usePreferencesStore } from "@/stores/preferences/preferences-provider";

export function LayoutControls() {
  const themeMode = usePreferencesStore((state) => state.themeMode);
  const resolvedThemeMode = usePreferencesStore((state) => state.resolvedThemeMode);
  const setThemeMode = usePreferencesStore((state) => state.setThemeMode);
  const themePreset = usePreferencesStore((state) => state.themePreset);
  const setThemePreset = usePreferencesStore((state) => state.setThemePreset);
  const contentLayout = usePreferencesStore((state) => state.contentLayout);
  const setContentLayout = usePreferencesStore((state) => state.setContentLayout);
  const navbarStyle = usePreferencesStore((state) => state.navbarStyle);
  const setNavbarStyle = usePreferencesStore((state) => state.setNavbarStyle);
  const sidebarVariant = usePreferencesStore((state) => state.sidebarVariant);
  const setSidebarVariant = usePreferencesStore((state) => state.setSidebarVariant);
  const sidebarCollapsible = usePreferencesStore((state) => state.sidebarCollapsible);
  const setSidebarCollapsible = usePreferencesStore((state) => state.setSidebarCollapsible);
  const font = usePreferencesStore((state) => state.font);
  const setFont = usePreferencesStore((state) => state.setFont);

  useEffect(() => {
    if (font) return;
    const saved = normalizeFont(document.documentElement.dataset.font);
    applyFont(saved);
    setFont(saved);
  }, [font, setFont]);

  function changePreset(preset: ThemePreset) {
    applyThemePreset(preset);
    setThemePreset(preset);
    void persistPreference("theme_preset", preset);
  }

  // The provider reacts to the store and applies the mode; this handler only
  // records the choice.
  function changeMode(mode: ThemeMode | "") {
    if (!mode) return;
    setThemeMode(mode);
    void persistPreference("theme_mode", mode);
  }

  function changeContentLayout(layout: ContentLayout | "") {
    if (!layout) return;
    applyContentLayout(layout);
    setContentLayout(layout);
    void persistPreference("content_layout", layout);
  }

  function changeNavbarStyle(style: NavbarStyle | "") {
    if (!style) return;
    applyNavbarStyle(style);
    setNavbarStyle(style);
    void persistPreference("navbar_style", style);
  }

  function changeSidebarVariant(value: SidebarVariant | "") {
    if (!value) return;
    setSidebarVariant(value);
    applySidebarVariant(value);
    void persistPreference("sidebar_variant", value);
  }

  function changeCollapseMode(value: SidebarCollapsible | "") {
    if (!value) return;
    setSidebarCollapsible(value);
    applySidebarCollapsible(value);
    void persistPreference("sidebar_collapsible", value);
  }

  function changeFont(value: FontKey | "") {
    if (!value) return;
    applyFont(value);
    setFont(value);
    void persistPreference("font", value);
  }

  function restoreDefaults() {
    changePreset(PREFERENCE_DEFAULTS.theme_preset);
    changeMode(PREFERENCE_DEFAULTS.theme_mode);
    changeContentLayout(PREFERENCE_DEFAULTS.content_layout);
    changeNavbarStyle(PREFERENCE_DEFAULTS.navbar_style);
    changeSidebarVariant(PREFERENCE_DEFAULTS.sidebar_variant);
    changeCollapseMode(PREFERENCE_DEFAULTS.sidebar_collapsible);
    changeFont(PREFERENCE_DEFAULTS.font);
  }

  return (
    <Popover>
      <PopoverTrigger asChild>
        <Button variant="ghost" size="icon" aria-label="Layout preferences">
          <Settings />
        </Button>
      </PopoverTrigger>
      <PopoverContent align="end" collisionPadding={8} className="max-w-[calc(100vw-1rem)]">
        <div className="flex flex-col gap-5">
          <div className="space-y-1.5">
            <h4 className="font-medium text-sm leading-none">Preferences</h4>
            <p className="text-muted-foreground text-xs">Theme, font, and layout for this console.</p>
          </div>
          <div className="space-y-3 **:data-[slot=toggle-group]:w-full **:data-[slot=toggle-group-item]:flex-1 **:data-[slot=toggle-group-item]:text-xs">
            <div className="space-y-1">
              <Label className="font-medium text-xs">Theme preset</Label>
              <Select value={themePreset} onValueChange={changePreset}>
                <SelectTrigger size="sm" aria-label="Theme preset" className="w-full text-xs">
                  <SelectValue placeholder="Preset" />
                </SelectTrigger>
                <SelectContent>
                  <SelectGroup>
                    {THEME_PRESET_OPTIONS.map((preset) => (
                      <SelectItem key={preset.value} className="text-xs" value={preset.value}>
                        <span
                          className="size-2.5 rounded-full"
                          style={{
                            backgroundColor:
                              (resolvedThemeMode ?? "light") === "dark" ? preset.primary.dark : preset.primary.light,
                          }}
                        />
                        {preset.label}
                      </SelectItem>
                    ))}
                  </SelectGroup>
                </SelectContent>
              </Select>
            </div>

            <div className="space-y-1">
              <Label className="font-medium text-xs">Font</Label>
              <Select value={font ?? PREFERENCE_DEFAULTS.font} onValueChange={changeFont}>
                <SelectTrigger size="sm" aria-label="Font" className="w-full text-xs">
                  <SelectValue placeholder="Select font" />
                </SelectTrigger>
                <SelectContent>
                  <SelectGroup>
                    {fontOptions.map((option) => (
                      <SelectItem key={option.key} className="text-xs" value={option.key}>
                        {option.label}
                      </SelectItem>
                    ))}
                  </SelectGroup>
                </SelectContent>
              </Select>
            </div>

            <div className="space-y-1">
              <Label className="font-medium text-xs">Theme mode</Label>
              <ToggleGroup
                size="sm"
                spacing={0}
                variant="outline"
                type="single"
                aria-label="Theme mode"
                value={themeMode}
                onValueChange={changeMode}
              >
                <ToggleGroupItem value="light" aria-label="Toggle light">
                  Light
                </ToggleGroupItem>
                <ToggleGroupItem value="dark" aria-label="Toggle dark">
                  Dark
                </ToggleGroupItem>
                <ToggleGroupItem value="system" aria-label="Toggle system">
                  System
                </ToggleGroupItem>
              </ToggleGroup>
            </div>

            <div className="space-y-1">
              <Label className="font-medium text-xs">Page layout</Label>
              <ToggleGroup
                size="sm"
                spacing={0}
                variant="outline"
                type="single"
                aria-label="Page layout"
                value={contentLayout}
                onValueChange={changeContentLayout}
              >
                <ToggleGroupItem value="centered" aria-label="Toggle centered">
                  Centered
                </ToggleGroupItem>
                <ToggleGroupItem value="full-width" aria-label="Toggle full-width">
                  Full width
                </ToggleGroupItem>
              </ToggleGroup>
            </div>

            <div className="space-y-1">
              <Label className="font-medium text-xs">Navbar behavior</Label>
              <ToggleGroup
                size="sm"
                spacing={0}
                variant="outline"
                type="single"
                aria-label="Navbar behavior"
                value={navbarStyle}
                onValueChange={changeNavbarStyle}
              >
                <ToggleGroupItem value="sticky" aria-label="Toggle sticky">
                  Sticky
                </ToggleGroupItem>
                <ToggleGroupItem value="scroll" aria-label="Toggle scroll">
                  Scroll
                </ToggleGroupItem>
              </ToggleGroup>
            </div>

            <div className="space-y-1">
              <Label className="font-medium text-xs">Sidebar style</Label>
              <ToggleGroup
                size="sm"
                spacing={0}
                variant="outline"
                type="single"
                aria-label="Sidebar style"
                value={sidebarVariant}
                onValueChange={changeSidebarVariant}
              >
                <ToggleGroupItem value="inset" aria-label="Toggle inset">
                  Inset
                </ToggleGroupItem>
                <ToggleGroupItem value="sidebar" aria-label="Toggle sidebar">
                  Sidebar
                </ToggleGroupItem>
                <ToggleGroupItem value="floating" aria-label="Toggle floating">
                  Floating
                </ToggleGroupItem>
              </ToggleGroup>
            </div>

            <div className="space-y-1">
              <Label className="font-medium text-xs">Sidebar collapse mode</Label>
              <ToggleGroup
                size="sm"
                spacing={0}
                variant="outline"
                type="single"
                aria-label="Sidebar collapse mode"
                value={sidebarCollapsible}
                onValueChange={changeCollapseMode}
              >
                <ToggleGroupItem value="icon" aria-label="Toggle icon">
                  Icon
                </ToggleGroupItem>
                <ToggleGroupItem value="offcanvas" aria-label="Toggle off-canvas">
                  OffCanvas
                </ToggleGroupItem>
              </ToggleGroup>
            </div>

            <Button type="button" size="sm" variant="outline" className="w-full text-xs" onClick={restoreDefaults}>
              Restore defaults
            </Button>
          </div>
        </div>
      </PopoverContent>
    </Popover>
  );
}
