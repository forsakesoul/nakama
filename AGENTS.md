# Nakama Agent Guidelines

## Versioning & Release (Before Local Acceptance)

- For any PR with user-facing features or bug fixes (skip for doc-only, CI-only, or pure chore/refactor PRs), bump `version` in `herdr-plugin.toml` (next patch unless minor/major is requested) **before** running `tests/live-recovery` and marking the PR ready for review.
- Bump minor (major from 1.0) for any incompatible change: something users or existing teams must act on, such as removed or renamed CLI flags/actions, config or persisted state needing migration, or protocol changes existing teams must adopt. `update`, `version --check` and the stale-binary warning flag a jump as incompatible when it changes the minor version on 0.x or the major version (a minor jump within 1.x such as `1.2.0 → 1.3.0` is not flagged) and send users to the release notes, which link this PR, so state the required user steps in the PR body.
- Verify the bumped version on a local build (`go build -trimpath -o /tmp/nk-ver ./cmd/nakama && /tmp/nk-ver version && rm -f /tmp/nk-ver`).
- Merging to `main` triggers `.github/workflows/release.yml` to publish `v<version>` automatically; completing the bump before local acceptance keeps `Herdr acceptance SHA` aligned with the final PR HEAD.
- After that workflow publishes the release, run `tools/notarize_release.sh v<version>` on the maintainer's Mac to sign and notarize the packages. Repackaging an existing tag through `workflow_dispatch` puts the unnotarized packages back, so run the script again afterwards. `--dry-run` still signs and submits to Apple; it only leaves the published release unchanged.

## Tests & Gates

- Before every commit, pass `gofmt -l .` (empty output) and `go vet ./...`, and run only the tests your change affects (`go test -run …`), adding `-race` when it touches concurrency; do not run the full suite locally. CI runs every test before merge with `tools/test.sh`, which splits `cmd/nakama` into small chunks (a single `go test ./...` runs close to the 10-minute default timeout on CI) and fails unless every listed test reports exactly once. Do not merge a PR until CI has passed on its latest commit. If you do need the whole suite on a local machine, run `SHARDS=4 tools/test.sh` so it does not saturate the CPU. Each `go test` and each chunk there gets a 20m timeout; change it with `TEST_TIMEOUT`, because a `-timeout` in GOFLAGS is overridden.
- Keep zero third-party Go dependencies (Go standard library only).

- Each iteration, review affected tests for obsolete behavior, duplicate assertions and avoidable setup or waits, and record what was removed, merged or sped up, or why no change was warranted. Remove a test only when its contract has been retired or you can name the surviving coverage for every distinct behavior, including failure and safety paths. Never use a deletion quota or weaken isolation, assertions or required gates to save time.

## Cross-Repo Contracts & i18n

- `cmd/nakama/compactgate.go` (`locks/<D>/`, `input/<D>.lock`, `ltDigest`, `contract.agents`) and `cmd/nakama/composer.go` (`emptyComposer`) are cross-process contracts shared with `awesome-skills/long-task/scripts/compact.py`. Update both repositories and their matching fixtures (`spec/conformance/v1/herdr/{composer,lock_key}.json` ↔ `awesome-skills/tests/fixtures/composer.json` and its golden digests) in lockstep.
- `spec/` is the protocol specification; `spec/conformance/v1/` is the single source of cross-language fixtures. When a fixture changes, regenerate `spec/conformance/v1/MANIFEST.sha256` (`TestConformanceManifest` prints the expected content) and update the matching `spec/v1/` clause in the same PR. Herdr persisted bytes (team state, ledger, identity fields, lock key D0, rule snapshots) are frozen by `spec/v1/profiles/herdr.md`.
- Route every user-facing Chinese string literal in non-test `.go` files through `L(...)` with a matching `en` entry in `cmd/nakama/i18n_catalog.go` (`TestCatalogComplete`).
- Keep `prompts/{zh,en}/*.md` semantically mirrored with identical `<!-- ... -->` markers (`TestPromptsPerLanguage`), and update `docs/reference{,.zh-CN}.md` together.
- PRs that change review rules (the protocol's code review method, `advisor.md`) follow the before/after comparison in `tests/prompt-eval/README.md`; ask the user before any model call.
- For other prompt changes that prescribe how the model replies or acts, compare the full before/after prompts on the same synthetic dialogue with `tests/prompt-eval/reply_check.py` before the first review, using the cheapest suitable model and at most 9 runs per variant per case. Fix the pass criteria (`--min-hit`, `--max-drop`) and the cases before seeing any result; if you change either afterwards, rerun everything and say why in the PR. Report the model, run counts, criteria and results in the PR. Typo-, formatting- and link-only edits are exempt. Get the user's approval before calling models unless this comparison is already authorized. Review-rule changes still follow the rule above.

## Local Live Acceptance (Rex by default, Herdr as a variant)

Before marking a non-draft feature or bug-fix PR ready for review, read `tests/live-recovery/README.md`, run both `gain` and `tight` across all 5 engines built from the exact PR HEAD SHA, and record `Herdr acceptance SHA: <full HEAD SHA>`. A skipped or failed run is never marked PASS. Before live acceptance, comment `@coderabbitai review` on the draft PR to trigger the automated review (drafts are not reviewed automatically) and resolve the valid findings first, so later commits do not force a rerun.
