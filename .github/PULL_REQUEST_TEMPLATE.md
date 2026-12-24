<!--
  Read CONTRIBUTING.md for the contribution and English-language rules.
-->

## Summary

<!-- One or two sentences: what changes and why. -->

## Change type

<!-- Put an x in the matching box. -->

- [ ] Bug fix (`fix`)
- [ ] Feature (`feat`)
- [ ] Documentation (`docs`)
- [ ] UI text (`i18n`)
- [ ] Refactor or cleanup (`refactor` / `chore`)
- [ ] Other:

## Related issue

<!-- e.g. Closes #123 -->

## Verification

<!-- Name the commands you ran and what they showed. Paste the result if useful. -->

- [ ] Go change: `go build ./...` · `go vet ./agent/` · `go test ./agent/` pass
- [ ] Web change: `npm run check` · `npm run build:static` pass
- [ ] Documentation change: `python3 -I scripts/check-doc-links.py` passes
- [ ] UI change: screenshots attached

## Language check

<!-- Leave empty for changes with no user-facing text. -->

- [ ] The agent's internal reasoning prompts (`agent/promptcatalog.go`, `agent_prompts`) were not translated.
- [ ] User-facing text is English, and new UI strings are keys in `web/messages/en.json`.
- [ ] Commands, payloads, code, URLs and logs remain verbatim.

## AI assistance and human review

- [ ] AI tools were used: <!-- yes / no (if yes, name the scope briefly) -->
- [ ] I personally read, understood, and tested every line changed in this PR.

## Authorized use

- [ ] The change does not encourage use outside the [authorized scope](../README.md#authorized-use-and-legal-notice)
      or applicable law. Verification ran only on owned or authorized targets, or in a local isolated environment.
- [ ] Test and scan artifacts are not committed.
