# web styles, scripts and edge proxy — clean-room spec

Status: spec written 2026-11-02 from observed behavior (imports, consumers,
generated output, message files). Implementation is authored from this document.
Every CSS custom property name, color value, selector, class name and message
string below is a contract: changing one changes the rendered UI or a script's
output. New source carries `SPDX-License-Identifier: MIT`.

## Scope

`src/app/globals.css`, `src/styles/presets/*.css`,
`src/styles/flag-icons/flags.css`, the i18n/theme scripts under `src/scripts/`,
`src/proxy.ts`, `src/proxy.disabled.ts`, `next-env.d.ts`, `vitest.config.ts`.

## `globals.css`

Import order is fixed and significant:

1. `tailwindcss`, `tw-animate-css`, `shadcn/tailwind.css`.
2. `../styles/presets/brutalist.css`, `soft-pop.css`, `tangerine.css`.

Dark variant: `@custom-variant dark (&:is(.dark *));`.

`@theme inline` maps Tailwind theme names to root variables:

- radius scale `sm`/`md`/`lg`/`xl`/`2xl`/`3xl`/`4xl` =
  `calc(var(--radius) ± {4,2,0,4,8,12,16}px)`; `lg` is the plain `--radius`.
- every color token in the table below as `--color-<token>: var(--<token>)`.
- `--font-heading: var(--font-sans)` and `--font-sans: var(--font-sans)`.

Token set (declared in `:root`, overridden in `.dark` unless noted):

`background foreground card card-foreground popover popover-foreground primary
primary-foreground secondary secondary-foreground muted muted-foreground accent
accent-foreground destructive border input ring chart-1 chart-2 chart-3 chart-4
chart-5 sidebar sidebar-foreground sidebar-primary sidebar-primary-foreground
sidebar-accent sidebar-accent-foreground sidebar-border sidebar-ring`, plus
`--radius: 0.625rem`, `--font-sans: var(--font-geist)`,
`--font-mono: var(--font-geist-mono)` in `:root` only. Default palette is the
neutral shadcn OKLCH palette (white/`oklch(0.145 0 0)` light; inverted dark;
`oklch(0.577 0.245 27.325)` destructive, `oklch(0.704 0.191 22.216)` dark
destructive; 10%/15% alpha borders and inputs in dark; chart-1..5
`0.87/0.556/0.439/0.371/0.269` neutral greys in both schemes).

Base layer: `*` gets `@apply border-border outline-ring/50`; `body` gets
`@apply bg-background text-foreground` and
`font-family: var(--font-sans), system-ui, sans-serif`; `html` gets
`@apply font-sans`.

Utilities layer:

- For every shadow step `2xs xs sm (also bare .shadow) md lg xl 2xl`, under
  `[data-theme-preset]:not([data-theme-preset="default"])`, the matching
  `.shadow*` class applies `box-shadow: var(--shadow*)`.
- Each `html[data-font="<key>"] body` sets `--font-sans` to the matching
  `--font-<kebab>`: `inter`, `notoSans`→`--font-noto-sans`,
  `nunitoSans`→`--font-nunito-sans`, `figtree`, `roboto`, `geist`,
  `raleway`, `dmSans`→`--font-dm-sans`, `publicSans`→`--font-public-sans`,
  `outfit`, `geistMono`→`--font-geist-mono`,
  `geistPixelSquare`→`--font-geist-pixel-square`,
  `jetBrainsMono`→`--font-jetbrains-mono`, `notoSerif`→`--font-noto-serif`,
  `robotoSlab`→`--font-roboto-slab`, `merriweather`, `lora`,
  `playfairDisplay`→`--font-playfair-display`.

Top level: `html { overscroll-behavior: none }`,
`.disable-transitions * { transition: none !important }`,
`[data-print-root] { display: none }`.

Print: `@media print` sets Letter `@page` with zero margin; forces html/body
to 8.5×11in, zero margin, hidden overflow; hides every `body > *` except
`[data-print-root]`; shows the root as a white 8.5×11in block; sizes
`[data-print-paper]` to the page with no shadow; sets
`print-color-adjust: exact` (plus `-webkit-` alias) on paper and descendants.

## Theme presets
Files `brutalist.css`, `soft-pop.css`, `tangerine.css`. Each opens with a
comment carrying `label: <display name>` and `value: <preset id>`. Rules:

- light: `:root[data-theme-preset="<value>"]`
- dark: `.dark:root[data-theme-preset="<value>"]`

Both blocks declare `--radius` and the complete token/shadow set used by
`globals.css`, including `--shadow-2xs` through `--shadow-2xl`. Values are the
existing per-preset OKLCH palette; all three are visually distinct (brutalist
square/sharp with offset hard shadows, soft-pop large radius/pastels, tangerine
warm orange). Presets only override variables; they never set paint
properties.

## Flag sprites
`[class*=" flag:"]` and `[class^="flag:"]` make an inline-block sized by
`--CountryFlagIcon-height` (default `1em`, width 1.5×) with
`background-size: cover`. Each flag class is escaped as `.flag\:<CODE>` and
sets one `background-image` data URI (`image/svg+xml`, URL-encoded SVG). The
265 codes are:

AC AD AE AF AG AI AL AM AO AQ AR AS AT AU AW AX AZ BA BB BD BE BF BG BH BI BJ
BL BM BN BO BQ BQ-BO BQ-SA BQ-SE BR BS BT BV BW BY BZ CA CC CD CF CG CH CI CK
CL CM CN CO CR CU CV CW CX CY CZ DE DJ DK DM DO DZ EC EE EG EH ER ES ES-CT ET
EU FI FJ FK FM FO FR GA GB GB-ENG GB-NIR GB-SCT GB-WLS GD GE GF GG GH GI GL GM
GN GP GQ GR GS GT GU GW GY HK HM HN HR HT HU IC ID IE IL IM IN IO IQ IR IS IT
JE JM JO JP KE KG KH KI KM KN KP KR KW KY KZ LA LB LC LI LK LR LS LT LU LV LY
MA MC MD ME MF MG MH MK ML MM MN MO MP MQ MR MS MT MU MV MW MX MY MZ NA NC NE
NF NG NI NL NO NP NR NU NZ OM PA PE PF PG PH PK PL PM PN PR PS PT PW PY QA RE
RO RS RU RW SA SB SC SD SE SG SH SI SJ SK SL SM SN SO SR SS ST SV SX SY SZ TA
TC TD TF TG TH TJ TK TL TM TN TO TR TT TV TW TZ UA UG UM US UY UZ VA VC VE VG
VI VN VU WF WS XA XC XK XO YE YT ZA ZM ZW

## `i18n-keys.ts`
`KeyDiff { missing: string[]; extra: string[] }`.
`flattenKeys(tree, prefix = "")`: recursive object walk; null, arrays and
primitives are leaves added only when `prefix` is non-empty; arrays are not
indexed.
`diffKeys(baseline, target)`: sorted `missing` (baseline minus target) and
`extra` (target minus baseline).
`isInSync(diff)`: both arrays empty.

## `check-i18n-keys.ts`

Reads `web/messages/ko.json` as baseline and `en/zh/es/ja` as targets, using
`diffKeys`/`flattenKeys`/`isInSync`. Prints a 64-char `─` rule, a header with
the baseline key count, one `[OK] <locale>.json — 일치` or
`[FAIL] <locale>.json — 불일치` line per target (missing/extra counts and up to
20 keys when failing), the rule again, then success text or an error and
`process.exit(1)`. Sorted keys and Korean output are contract.

## `i18n-keys.test.ts`
Vitest suite: all five locale key sets equal to `ko` (non-zero baseline
asserted); the synthetic baseline `a,a.b,a.c` vs target `a,a.b,a.d` yields
missing `a.c` / extra `a.d` and `isInSync === false`; flattening
`{a:{b:"x"},c:["y"]}` yields `{a.b,c}`.

## `extract-i18n.ts`

Recursively parses `src/**/*.ts|tsx` with the TypeScript AST, skipping
`scripts`, `node_modules`, `.next`, and files with no Han character
(`\p{Script=Han}`). Records three kinds:

- string: string literal (including substitution-free template literals) whose
  text contains Han;
- template: substitution template whose literal parts contain Han; text is
  rebuilt with `{var0}`, `{var1}`… markers and the original expressions are
  kept as placeholders;
- jsx: JSX text whose whitespace-collapsed, trimmed form contains Han.

Namespaces come from the file path relative to `src`: strip `.ts(x)`, strip
route-group parentheses and one leading `_` per segment, replace runs of
non-alphanumeric (except Hangul) with `-`. Keys are the first 8 hex chars of
the SHA-1 of the text, stored under `ns\0key` (unique). Occurrences are
`path:line`.

Outputs under `web/messages/` (mkdir recursive): `zh.json` (nested
namespace→key→text), `ko.json` (same skeleton, empty strings),
`zh.sources.json` (key→text/kind/placeholders/sorted occurrences, keys
sorted). Trees are recursively key-sorted. Re-extraction replaces extracted
top-level namespaces and preserves existing top-level namespaces that the
scan did not produce; unreadable/missing JSON becomes `{}`. Ends with a
summary report (counts by kind, occurrence total, namespace count, top 15
namespaces, Han-line coverage) and file list.

## `generate-theme-presets.ts`
Scans `src/styles/presets/*.css`; errors if absent. Per file reads first
`label:` and `value:` and the first `--primary` in the light rule
(`:root[data-theme-preset=...]`) and dark rule (`.dark:root[...]`), warning
and falling back to filename/empty when absent. Prefixes a `Default` entry
whose primary comes from the first `--primary` in `globals.css` `:root` and
`.dark`. Regenerates only the `// --- generated:themePresets:start ---` …
`end ---` block in `src/lib/preferences/theme.ts` exporting
`THEME_PRESET_OPTIONS`, `THEME_PRESET_VALUES` and `ThemePreset`, then formats
the whole file with Biome `format` over stdin; unchanged content prints
`ℹ️  No changes in theme.ts`, otherwise writes and prints a success line.
Failures exit 1.

## `theme-boot.tsx`

Returns an inline `<script dangerouslySetInnerHTML>` run in `<head>`. The
embedded IIFE reads each of `theme_mode`, `theme_preset`, `font`,
`content_layout`, `navbar_style`, `sidebar_variant`, `sidebar_collapsible`
according to `PREFERENCE_PERSISTENCE[key]` (`localStorage`, else cookie for
`client-cookie`/`server-cookie`), falling back to `PREFERENCE_DEFAULTS`.
`theme_mode` must be `light|dark|system`, otherwise the default; `system`
resolves through `matchMedia("(prefers-color-scheme: dark)")`. It toggles
`.dark`, sets all seven `data-*` attributes and `colorScheme`, and warns
`ThemeBootScript error:` on failure. Serialized config is injected at build
time.

## Proxy
`proxy(request)`: `NEXT_PUBLIC_MOCK=1` → `NextResponse.next()`. Otherwise
cookie `kudeta_token` gates: absent + non-auth page → redirect `/login`;
present + auth page (`/login`, `/setup` and subpaths) → redirect
`/function/tasks`; else next. Matcher skips `_next/static`, `_next/image`,
`favicon.ico`, `api/`, and png/jpg/jpeg/gif/webp/svg/ico/woff/woff2/ttf/otf.

`proxy.disabled.ts` is the disabled template: always `next()`, matcher
`/:path*`.

## `next-env.d.ts` / `vitest.config.ts`

`next-env.d.ts`: `next`, `next/image-types/global` references and
`.next/types/routes.d.ts` import; Next regenerates it, so keep the SPDX line.
`vitest.config.ts`: `@` alias to `src`, `jsdom`, `src/**/*.test.ts(x)`.
