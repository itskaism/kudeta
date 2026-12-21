// SPDX-License-Identifier: AGPL-3.0-or-later

export interface ScopeSuggestion {
  rules: string[];
  primaryLabel: string;
  source: string;
}

const FILE_EXTENSIONS = new Set([
  "apk",
  "asp",
  "aspx",
  "astro",
  "avi",
  "bak",
  "bin",
  "bmp",
  "bz2",
  "cer",
  "cfg",
  "cjs",
  "class",
  "conf",
  "crt",
  "css",
  "csv",
  "db",
  "deb",
  "dll",
  "dmg",
  "doc",
  "docx",
  "dylib",
  "ear",
  "env",
  "eot",
  "err",
  "exe",
  "gif",
  "go",
  "gql",
  "graphql",
  "gz",
  "har",
  "hcl",
  "htm",
  "html",
  "ico",
  "img",
  "ini",
  "ipa",
  "iso",
  "jar",
  "java",
  "jpeg",
  "jpg",
  "js",
  "json",
  "jsp",
  "jsx",
  "key",
  "less",
  "lock",
  "log",
  "map",
  "md",
  "min",
  "mjs",
  "mkv",
  "mov",
  "mp3",
  "mp4",
  "old",
  "orig",
  "otf",
  "out",
  "p12",
  "pcap",
  "pcapng",
  "pdf",
  "pem",
  "pfx",
  "php",
  "pid",
  "pl",
  "png",
  "ppt",
  "pptx",
  "proto",
  "pub",
  "py",
  "rar",
  "rb",
  "rpm",
  "rs",
  "scss",
  "sh",
  "so",
  "sock",
  "sql",
  "sqlite",
  "sqlite3",
  "svelte",
  "svg",
  "swp",
  "tar",
  "temp",
  "tf",
  "tfvars",
  "tgz",
  "tmp",
  "toml",
  "ts",
  "tsv",
  "tsx",
  "ttf",
  "txt",
  "vue",
  "war",
  "wasm",
  "wav",
  "webp",
  "woff",
  "woff2",
  "xls",
  "xlsx",
  "xml",
  "xz",
  "yaml",
  "yml",
  "zip",
]);

const KNOWN_BARE_TLDS = new Set([
  // Common gTLDs & tech TLDs
  "academy",
  "agency",
  "ai",
  "app",
  "arpa",
  "art",
  "bank",
  "biz",
  "blog",
  "build",
  "cc",
  "chat",
  "click",
  "cloud",
  "club",
  "co",
  "codes",
  "com",
  "company",
  "corp",
  "data",
  "design",
  "dev",
  "digital",
  "docs",
  "edu",
  "email",
  "example",
  "finance",
  "fm",
  "fun",
  "gg",
  "global",
  "gov",
  "group",
  "health",
  "help",
  "home",
  "host",
  "hosting",
  "inc",
  "info",
  "int",
  "internal",
  "invalid",
  "io",
  "labs",
  "lan",
  "link",
  "live",
  "llc",
  "local",
  "localhost",
  "ltd",
  "ly",
  "mail",
  "me",
  "media",
  "mil",
  "mobi",
  "net",
  "network",
  "news",
  "onion",
  "online",
  "org",
  "page",
  "pro",
  "run",
  "security",
  "server",
  "services",
  "shop",
  "site",
  "social",
  "software",
  "solutions",
  "space",
  "store",
  "studio",
  "support",
  "systems",
  "team",
  "tech",
  "test",
  "to",
  "tools",
  "top",
  "tv",
  "vip",
  "wiki",
  "work",
  "works",
  "world",
  "xyz",
  "zone",
  // Common ccTLDs (excluding ones that collide with common code/file extensions like .go/.rs/.py/.sh/.pl/.so/.md/.io handled above)
  "ae",
  "ar",
  "at",
  "au",
  "bd",
  "be",
  "br",
  "ca",
  "ch",
  "cl",
  "cn",
  "cz",
  "de",
  "dk",
  "es",
  "eu",
  "fi",
  "fr",
  "gr",
  "hk",
  "hu",
  "id",
  "ie",
  "il",
  "in",
  "it",
  "jp",
  "ke",
  "kr",
  "mx",
  "my",
  "ng",
  "nl",
  "no",
  "nz",
  "ph",
  "pk",
  "pt",
  "ro",
  "ru",
  "sa",
  "se",
  "sg",
  "th",
  "tr",
  "tw",
  "ua",
  "uk",
  "us",
  "vn",
  "za",
]);

const URL_RE = /\bhttps?:\/\/[^\s<>"'()[\]{}]+/gi;
const IPV4_CIDR_RE = /(?<![\w./-])(\d{1,3}(?:\.\d{1,3}){3}(?:\/\d{1,3})?)(?![\w/-]|\.\d)/g;
const BARE_HOST_RE =
  /(^|[\s([{"'`,;:=])((?:\*\.)?(?:[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?\.)+[a-zA-Z]{2,24})(?=$|[\s)\]}"'`,;:/?#])/g;

function stripTrailingPunctuation(raw: string): string {
  return raw.replace(/[.,;:!?)}\]]+$/, "");
}

function isValidIPv4(ip: string): boolean {
  const parts = ip.split(".");
  if (parts.length !== 4) return false;
  for (const part of parts) {
    if (!/^\d{1,3}$/.test(part)) return false;
    if (part.length > 1 && part.startsWith("0")) return false;
    const num = Number(part);
    if (!Number.isInteger(num) || num < 0 || num > 255) return false;
  }
  return true;
}

function normalizeIPv4OrCIDR(raw: string): string | null {
  const slashIdx = raw.indexOf("/");
  if (slashIdx === -1) {
    return isValidIPv4(raw) ? raw : null;
  }
  const ip = raw.slice(0, slashIdx);
  const prefixRaw = raw.slice(slashIdx + 1);
  if (!isValidIPv4(ip) || !/^\d{1,2}$/.test(prefixRaw)) return null;
  const prefix = Number(prefixRaw);
  if (!Number.isInteger(prefix) || prefix < 0 || prefix > 32) return null;
  return `${ip}/${prefix}`;
}

function isValidHostname(host: string, fromUrl: boolean): boolean {
  const lower = host.toLowerCase().replace(/\.$/, "");
  if (!lower || lower.length > 253) return false;
  if (isValidIPv4(lower)) return true;

  const withoutWildcard = lower.startsWith("*.") ? lower.slice(2) : lower;
  const labels = withoutWildcard.split(".");
  if (labels.length < 2) return false;

  for (const label of labels) {
    if (!label || label.length > 63) return false;
    if (!/^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?$/.test(label)) return false;
  }

  const tld = labels[labels.length - 1];
  if (!/^[a-z]{2,24}$/.test(tld)) return false;

  if (!fromUrl) {
    if (FILE_EXTENSIONS.has(tld)) return false;
    if (!KNOWN_BARE_TLDS.has(tld)) return false;
  }
  return true;
}

function maskRange(chars: string[], start: number, end: number): void {
  for (let i = start; i < end && i < chars.length; i++) {
    chars[i] = " ";
  }
}

export function suggestScopeRulesFromText(text: string): ScopeSuggestion {
  if (!text || !text.trim()) {
    return { rules: [], primaryLabel: "", source: "" };
  }

  const hits: { index: number; target: string }[] = [];
  const chars = Array.from(text);

  // 1. Parse explicit HTTP(S) URLs first and mask them so URL paths/filenames aren't re-parsed.
  for (const match of text.matchAll(URL_RE)) {
    const raw = stripTrailingPunctuation(match[0]);
    const start = match.index ?? 0;
    const end = start + match[0].length;
    try {
      const parsed = new URL(raw);
      const hostname = parsed.hostname.toLowerCase().replace(/\.$/, "");
      if (isValidIPv4(hostname) || isValidHostname(hostname, true)) {
        hits.push({ index: start, target: hostname });
        maskRange(chars, start, end);
      }
    } catch {
      // Malformed URL; ignore.
    }
  }

  const afterUrls = chars.join("");

  // 2. Parse explicit IPv4 and IPv4/CIDR targets.
  for (const match of afterUrls.matchAll(IPV4_CIDR_RE)) {
    const candidate = match[1];
    const start = match.index ?? 0;
    const normalized = normalizeIPv4OrCIDR(candidate);
    if (normalized) {
      hits.push({ index: start, target: normalized });
      maskRange(chars, start, start + candidate.length);
    }
  }

  const afterIps = chars.join("");

  // 3. Parse bare hostnames / wildcard hosts (skipping emails, file paths, extensions, and versions).
  for (const match of afterIps.matchAll(BARE_HOST_RE)) {
    const prefix = match[1] ?? "";
    const candidate = match[2];
    const start = (match.index ?? 0) + prefix.length;
    const lower = candidate.toLowerCase();

    // Skip if preceded immediately by '@' (email address) or '/' / '\' (file path).
    const prevChar = start > 0 ? afterIps[start - 1] : "";
    if (prevChar === "@" || prevChar === "/" || prevChar === "\\") continue;

    if (isValidHostname(lower, false)) {
      hits.push({ index: start, target: lower });
    }
  }

  hits.sort((a, b) => a.index - b.index);

  const seen = new Set<string>();
  const targets: string[] = [];
  for (const hit of hits) {
    if (seen.has(hit.target)) continue;
    seen.add(hit.target);
    targets.push(hit.target);
  }

  if (targets.length === 0) {
    return { rules: [], primaryLabel: "", source: "" };
  }

  const rules = targets.map((target) => `allow ${target}`);
  const primaryLabel = targets.length === 1 ? targets[0] : `${targets[0]} (+${targets.length - 1})`;
  return {
    rules,
    primaryLabel,
    source: rules.join("\n"),
  };
}
