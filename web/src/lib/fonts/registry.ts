// SPDX-License-Identifier: AGPL-3.0-or-later

export const fontRegistry = {
  geist: "Geist",
  geistMono: "Geist Mono",
  geistPixelSquare: "Geist Pixel",
} as const;

export type FontKey = keyof typeof fontRegistry;

export const fontOptions = (Object.keys(fontRegistry) as FontKey[]).map((key) => ({ key, label: fontRegistry[key] }));

export function normalizeFont(value: string | null | undefined): FontKey {
  if (value === "jetBrainsMono") return "geistMono";
  return value && Object.hasOwn(fontRegistry, value) ? (value as FontKey) : "geist";
}
