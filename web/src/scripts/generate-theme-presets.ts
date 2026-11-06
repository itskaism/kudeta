// SPDX-License-Identifier: AGPL-3.0-or-later

/**
 * Theme preset metadata generator: `npm run generate:presets`.
 *
 * Reads `label:` and `value:` from every `src/styles/presets/*.css` plus the
 * light/dark `--primary` of the preset and of the default palette in
 * `globals.css`, then rewrites the marked block in `lib/preferences/theme.ts`
 * and formats the result with Biome.
 */

import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";

const presetDir = path.resolve(__dirname, "../styles/presets");
const outputPath = path.resolve(__dirname, "../lib/preferences/theme.ts");
const globalStylesPath = path.resolve(__dirname, "../app/globals.css");

if (!fs.existsSync(presetDir)) {
  console.error(`❌ Preset directory not found at: ${presetDir}`);
  process.exit(1);
}

const files = fs.readdirSync(presetDir).filter((file) => file.endsWith(".css"));
if (files.length === 0) {
  console.warn("⚠️ No preset CSS files found. Only default preset will be included.");
}

const presets = files.map((file) => {
  const content = fs.readFileSync(path.join(presetDir, file), "utf8");
  const labelMatch = content.match(/label:\s*(.+)/);
  const valueMatch = content.match(/value:\s*(.+)/);

  if (!labelMatch) console.warn(`⚠️ No 'label:' found in ${file}, using filename as fallback.`);
  if (!valueMatch) console.warn(`⚠️ No 'value:' found in ${file}, using filename as fallback.`);

  const primary = {
    light: content.match(/:root\[data-theme-preset="[^"]*"\][\s\S]*?--primary:\s*([^;]+);/)?.[1]?.trim() ?? "",
    dark: content.match(/\.dark:root\[data-theme-preset="[^"]*"\][\s\S]*?--primary:\s*([^;]+);/)?.[1]?.trim() ?? "",
  };

  if (!primary.light || !primary.dark) {
    console.warn(`⚠️ Missing --primary for ${file} (light or dark). Check CSS syntax.`);
  }

  return {
    label: labelMatch?.[1]?.trim() ?? file.replace(".css", ""),
    value: valueMatch?.[1]?.trim() ?? file.replace(".css", ""),
    primary,
  };
});

let globalContent = "";
try {
  globalContent = fs.readFileSync(globalStylesPath, "utf8");
} catch (error) {
  console.error(`❌ Could not read globals.css at ${globalStylesPath}`);
  console.error(error);
  process.exit(1);
}

const defaultPrimary = {
  light: /:root\s*{[^}]*--primary:\s*([^;]+);/.exec(globalContent)?.[1]?.trim() ?? "",
  dark: /\.dark\s*{[^}]*--primary:\s*([^;]+);/.exec(globalContent)?.[1]?.trim() ?? "",
};

presets.unshift({ label: "Default", value: "default", primary: defaultPrimary });

const generatedBlock = `// --- generated:themePresets:start ---

export const THEME_PRESET_OPTIONS = ${JSON.stringify(presets, null, 2)} as const;

export const THEME_PRESET_VALUES = THEME_PRESET_OPTIONS.map((p) => p.value);

export type ThemePreset = (typeof THEME_PRESET_OPTIONS)[number]["value"];

// --- generated:themePresets:end ---`;

const fileContent = fs.readFileSync(outputPath, "utf8");
const updated = fileContent.replace(
  /\/\/ --- generated:themePresets:start ---[\s\S]*?\/\/ --- generated:themePresets:end ---/,
  generatedBlock,
);

function main(): void {
  const biomeBin = require.resolve("@biomejs/biome/bin/biome");
  const formatted = execFileSync(process.execPath, [biomeBin, "format", "--stdin-file-path", outputPath], {
    input: updated,
    encoding: "utf8",
  });

  if (formatted === fileContent) {
    console.log("ℹ️  No changes in theme.ts");
    return;
  }

  fs.writeFileSync(outputPath, formatted);
  console.log("✅ theme.ts updated with new theme presets");
}

try {
  main();
} catch (error) {
  console.error("❌ Unexpected error while generating theme presets:", error);
  process.exit(1);
}
