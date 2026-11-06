#!/usr/bin/env python3
"""Check the static web export (`web/out`) for non-English UI text.

The product ships one English interface. Chinese and Korean strings linger
easily after a translation layer is removed, and a regression is invisible until
someone reads the page. This gate fails the build on any Han, Hiragana, Katakana
or Hangul character in the exported HTML, so the UI stays English without manual
review.

It checks project-owned surface, not user data
---------------------------------------------
`web/out` holds the server-rendered shell, the client bundle's prerendered text
and the mock demo data compiled in by the project. Those are all strings the
repository owns. Material fetched at runtime is different: an asset title, a
scanned page, a chat message, an LLM answer or anything an operator types may be
in any script, and this gate never sees it after hydration. That is deliberate —
a Chinese page title is correct output, not a leak.

Raw file contents are scanned, inline scripts and React Server Components flight
data included, because visible text also travels there as JSON-shaped strings.
The export's `.txt` flight payloads are scanned for the same reason. Stripping
tags or reading HTML alone would miss those paths.

Known gap: client-only chunks under `_next/static/chunks` are not scanned.
They carry the bundle and any library-embedded script data (numeric formatters
ship Japanese and Korean numerals), which would drown the signal. A stale chunk
can therefore keep an old catalog after a partial rebuild; run a clean build
(remove `.next`) when the gate and the browser disagree.

Deliberate exceptions
---------------------
A character that must stay visible for a real reason (a proper noun in its own
script, a provider's untranslated wire token) goes into `ALLOWED` below with the
reason next to it. Keep the set narrow; it is the only way through the gate.

Out of scope: pages the browser builds only after hydration, which is where
runtime data lands (see above). Language codes in attributes and URLs (`zh-CN`)
are ASCII and pass automatically.

Standard library only, no network.
Run: `python3 -I scripts/check-web-english.py [out directory]`
(default: `web/out` under the repository root; CI calls it from the `web`
working directory as `python3 -I ../scripts/check-web-english.py`).
"""
import os
import re
import subprocess
import sys

# Script blocks that never belong in the English UI: Han (extension A,
# unified, compatibility, supplementary planes), Hiragana, Katakana and
# Hangul syllables/Jamo. Latin, digits, punctuation and symbols are not listed.
NON_ENGLISH = re.compile(
    "["
    "\u3400-\u4dbf"  # CJK extension A
    "\u4e00-\u9fff"  # CJK unified ideographs
    "\uf900-\ufaff"  # CJK compatibility ideographs
    "\U00020000-\U0002ffff"  # CJK supplementary planes
    "\u3040-\u309f"  # Hiragana
    "\u30a0-\u30ff"  # Katakana
    "\uac00-\ud7af"  # Hangul syllables
    "\u1100-\u11ff"  # Hangul Jamo
    "]"
)

# Characters kept visible on purpose. Add the character and the reason together.
# Example: ALLOWED = {"中", "文"}  # language switcher label
ALLOWED: set = set()


def find_out_dir() -> str:
    """Return the export directory: the argument, else `web/out` at the root."""
    if len(sys.argv) > 1:
        return os.path.abspath(sys.argv[1])
    root = subprocess.check_output(
        ["git", "rev-parse", "--show-toplevel"], text=True
    ).strip()
    return os.path.join(root, "web", "out")


def main() -> int:
    out_dir = find_out_dir()
    if not os.path.isdir(out_dir):
        print(
            f"error: no directory to check — {out_dir}\n"
            "run `npm run build:static` first to produce the static export."
        )
        return 2

    checked = 0
    offenders = []  # (relative path, count, distinct characters)
    for dirpath, _dirnames, filenames in os.walk(out_dir):
        for name in filenames:
            if not name.endswith((".html", ".txt")):
                continue
            checked += 1
            path = os.path.join(dirpath, name)
            with open(path, encoding="utf-8", errors="ignore") as fh:
                text = fh.read()
            found = [ch for ch in NON_ENGLISH.findall(text) if ch not in ALLOWED]
            if found:
                rel = os.path.relpath(path, out_dir)
                kinds = "".join(sorted(set(found)))
                offenders.append((rel, len(found), kinds))

    print(f"checked {checked} HTML and flight files (target: {out_dir})")
    if offenders:
        print(f"non-English text in {len(offenders)} files — the UI must be English:")
        for rel, count, kinds in offenders:
            preview = kinds if len(kinds) <= 30 else kinds[:30] + "…"
            print(f"  out/{rel}: {count} characters · kinds {preview}")
        print(
            "\nTranslate to English, or add a deliberately kept character to "
            "ALLOWED in scripts/check-web-english.py with its reason."
        )
        return 1
    if checked == 0:
        print("warning: no files checked — verify the build produced files.")
        return 2
    print("0 non-English characters — the exported UI is English.")
    return 0


if __name__ == "__main__":
    sys.exit(main())
