# Validation Guide

Use the smallest check that proves the change, then broaden when the touched
surface is shared.

Frame changes: `go test ./internal/core/engine -run TestFrameExtractionAndInput
-count=1` checks scoped extraction, closed shadow roots, trusted mouse/keyboard
input, and ref recovery in same-process, cross-site OOPIF and nested frames.
It needs Chrome and uses production launcher flags, because Rod's default test
launcher disables site isolation. `go test -short ./...` skips this browser test.

For changes to the page identity of a visible Chrome, run
`GHOSTCHROME_TEST_HEADED=1 go test -count=1 -run TestVisibleChrome ./internal/core/engine`.
It opens a window and compares the page, a popup and a second session.

For popup and OAuth changes, run
`go test -race -count=1 -run 'TestOAuthPopup|TestClosedPlainTab' ./internal/surface/mcp`
and `go test -race -count=1 -run TestSessionReturnsToPopupOpener ./internal/runtime`.
They use Chrome and a local fake identity provider on another site, including
a login button inside a cross-site frame.

## Core Commands

| Command | What it proves |
|---|---|
| `go build ./...` | All Go packages compile. |
| `go test -short ./...` | Short Go suite without integration tests. |
| `go test ./internal/core/engine/...` | Engine-focused tests from project docs. |
| `go test ./internal/ops/...` | Catalog self-consistency and generated-file freshness. |
| `go generate ./internal/ops/...` | Regenerates the contract and the JSONL/MCP/AI registrations. |
| `just test` | Project shortcut for `go test -short ./...`. |
| `just contract` | Project shortcut for command contract generation. |
| `just test-all` | Go short tests plus both SDK hermetic suites. |

## SDK Commands

```bash
cd sdk/typescript && bun install && bunx tsc --noEmit && bun test
cd sdk/python && python3 -m unittest discover -s tests -q
```

Use these when `contracts/commands.json`, SDK wrappers, SDK types, or JSONL
agent behavior changes.

## Live Shape Measurement

Run this before changing SDK result types or docs that claim JSONL result
shapes:

```bash
google-chrome --headless=new --remote-debugging-port=9222 --user-data-dir=/tmp/gc-measure about:blank &
scripts/measure-agent-ops.sh
```

The measured output is ground truth for runtime result shapes.

## End-To-End Smoke

Requires a running Chrome on port 9222:

```bash
go build -o .local/bin/ghostchrome ./cmd/ghostchrome
GHOSTCHROME_BIN="$PWD/.local/bin/ghostchrome" bun run sdk/examples/typescript/chronovet.ts https://www.chronovet.fr/
GHOSTCHROME_BIN="$PWD/.local/bin/ghostchrome" python3 sdk/examples/python/chronovet.py https://www.chronovet.fr/
```

Or use the shortcut:

```bash
just e2e
```

Do not start a local dev server unless the user explicitly asks for it.

## Practical Validation Matrix

Passive navigation inspection regressions:
`go test ./internal/core/engine -run 'TestChallengeInspection|TestPassiveInspection' -count=1`.
The selector regression requires Chrome; the deadline regression uses a stalled
CDP client without a browser or network requests.

Check MCP retention and cleanup with
`go test -short -race -count=1 -run '^Test(ClosedSessionReleasesRodState|DialogRegistryAcrossRequestClones)$' ./internal/core/engine`.
With Chrome available, run
`go test -race -count=1 -run '^(TestSnapshotNetworkRetention|TestAttachedServerReleasesOnlyItsTabs|TestPersistentProfileIsSharedBetweenServers|TestSnapshotStableCancellationUnblocksTabs)$' ./internal/surface/mcp`
and
`go test -race -count=1 -run '^(TestNavigateUsesEventHub|TestReacquireDropsClosedTargets|TestCloseCreatedTabsCompletesBeforeHandoff)$' ./internal/core/engine`.
These checks assert live resource ownership and network contents. Repeat
the session test on Rod upgrades. `internal/core/engine/rod_state.go` depends
on the pinned version's private cache keys to evict detached sessions.
Measure process memory separately on the target operating system.

The `conformance-10k` CI job also runs the browser work and payload checks.
With Chrome available, reproduce them with
`go test -count=1 -v ./internal/core/engine ./internal/surface/mcp -run '^Test(BrowserWorkBudget|ObserverHistoryCost|CompactSnapshotBudget|CompactSnapshotRefs|ActionWatchCleanup|PopupLostMouseRelease)$'`.
These tests count CDP calls, allocations, output bytes and live resources.
Wall-clock measurements belong in separate runs on the target machine.

| Change type | Minimum validation |
|---|---|
| README or docs only | Read rendered markdown or inspect diff. |
| One CLI command | `go test -short ./...` or targeted package tests, plus `go build ./...`. |
| Engine behavior | Targeted `go test` for the touched engine area, then `go test -short ./...`. |
| Op catalog/surfaces | `go generate ./internal/ops/...`, `go test ./internal/ops/...`, SDK coverage tests. |
| JSONL result shapes | Build binary, run `scripts/measure-agent-ops.sh`, update SDK tests. |
| TypeScript SDK | `cd sdk/typescript && bun install && bunx tsc --noEmit && bun test`. |
| Python SDK | `cd sdk/python && python3 -m unittest discover -s tests -q`. |
| Cross-surface behavior | `just test-all`, then targeted e2e if browser-visible. |


## CI and release checks

The CI workflow runs on pushes and pull requests to main, on manual dispatch,
and through `release.yml` for release tags. Feature branches have no CI run:
validate them locally before merging to main. There is no `develop` branch. It includes Linux race tests, lint, the 10k-operation
conformance loop, Linux integration, Windows smoke tests, both SDKs, the GitHub
launcher (Linux, Windows) and the Docker image. macOS has no CI job for now.
Match the Go version in `go.mod` and the Bun/linter versions in
`.github/workflows/ci.yml` when reproducing a CI failure.

The security workflow uses `bun install --frozen-lockfile --ignore-scripts`
and `bun audit --audit-level=high`. It must fail on installation or audit
errors. Run it when changing workspace manifests, the lockfile, or its workflow.
Check the branch runs before creating a release tag, then verify the tag's CI,
security, and release runs. A successful build alone does not prove CI passed.

`.gitattributes` keeps text files in LF format on every OS. Generated-file
freshness checks intentionally compare exact bytes, including line endings.


The process-local vehicle cache example has focused hermetic coverage:
`python3 -m unittest discover -s sdk/examples/python -p test_vehicle_cache.py -v`.
It makes no browser or external HTTP calls.
