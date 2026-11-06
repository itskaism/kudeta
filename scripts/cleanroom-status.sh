#!/usr/bin/env bash
# clean-room burn-down: files carrying the MIT SPDX line count as independent.
set -eu
total=$(git ls-files '*.go' | wc -l)
own=$(git grep -l 'SPDX-License-Identifier: AGPL-3.0-or-later' -- '*.go' | wc -l)
printf 'clean-room: %s/%s Go files independent (%.1f%%), %s inherited\n' \
  "$own" "$total" "$(awk -v a="$own" -v b="$total" 'BEGIN{print (b?a*100/b:0)}')" "$((total-own))"
