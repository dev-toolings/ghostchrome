# Validation Guide

Use the smallest check that proves the change, then broaden when the touched
surface is shared.

Frame changes: `go test ./internal/core/engine -run TestFrameExtractionAndInput
-count=1` checks scoped extraction, closed shadow roots, trusted mouse/keyboard
input, and ref recovery in same-process, cross-site OOPIF and nested frames.
It needs Chrome and uses production launcher flags, because Rod's default test
launcher disables site isolation. Repeat this test with Chrome Headless Shell
when changing its launch options. Without `--site-per-process` the shell may
keep cross-site frames in the main renderer. `go test -short ./...` skips this
browser test.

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
| `go test -race -count=1 ./internal/core/scenario` | Scenario validation, cancellation, delivery, isolation and WebDriver cleanup. Chrome is required for the full suite. |
| `go generate ./internal/ops/...` | Regenerates the contract and the JSONL/MCP/AI registrations. |
| `just test` | Project shortcut for `go test -short ./...`. |
| `just contract` | Project shortcut for command contract generation. |
| `just test-all` | Go short tests plus both SDK hermetic suites. |

## Scenario checks

Use the [loopback harness](../tools/benchmark/README.md#verified-scenarios)
for positive cases, injected failures, independent order counts, concurrent
clients, recording import and measured SDK responses. Run
`go test -race -count=1 ./internal/surface/cli -run TestRecordingImportRoundTrip`
to exercise actual recording and listener teardown. Check bound refs, target
metadata reads and tab switching with
`go test -race -count=1 ./internal/surface/mcp -run 'TestBoundRefs|TestNavigationDiscards|TestSnapshotMetadataBudget'`.
Check the interactive text format, the HTML path without Chrome and the
form action budgets with
`go test -count=1 -v ./internal/core/engine ./internal/surface/mcp -run 'TestSnapshotText|TestInvalidSnapshotFormat|TestHTMLSnapshot|TestReadHTMLText|TestForm(Action|DiffTree)Budget'`.
Check hover movement, session setup and file chooser events with
`go test -count=1 -v ./internal/core/engine -run 'TestPointer|TestPreviewSessionBudget|TestFileChooserSurvivesNavigation'`.
Check shell selection and service configuration with
`go test -short -count=1 ./cmd/ghostchrome-mcp ./internal/setup -run 'TestHeadlessShellOptions|TestOptionsFromEnvHeadlessDefault|TestActivationServiceFiles'`.
Check MCP reinstalls, permission retention and registration conflicts with
`go test -count=1 ./internal/setup -run 'TestSetupMCPReinstall|TestManagedActivationRoundtrip|TestSetupSwitchPreserves'`.
For changes to AX decoding, run
`go test -count=1 -v ./internal/core/engine -run 'TestAXProjectionBudget|TestAXFlatteningBudget|TestBrowserWorkBudget|TestFrameExtractionAndInput'`.
The projection test compares the fields used for extraction against the
generated CDP types on the same bytes and measures allocations.
Check the cost of polling with
`go test -count=1 -v ./internal/core/engine ./internal/core/scenario -run 'TestScopedSelectorBudget|TestSelectorPollBudget|TestCSSObservationBudget|Test(Ref|Locator|Frame)ObjectBudget'`.
The engine tests probe leftover handles on the original page. Scenario CSS
assertions must return a value in one call, including counts and missing nodes.
Use a private temporary home for browser checks. Avoid attaching to a session
that has other users.

For an opt-in eight-hour run, exercise the long-lived Chromium pool with
`GHOSTCHROME_SOAK=1 GHOSTCHROME_SOAK_DURATION=8h go test -count=1 -timeout 9h -v -run '^TestScenarioDuration$' ./internal/core/scenario`.
It alternates accepted replies, rejected writes and cancellation after a
server acknowledgement while a peer completes. It checks context release
after every pair and samples the Go heap every five minutes. This exercises
different behavior from `TestConformanceDuration` in the engine package.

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

Check the on-demand transport with
`go test -short -race ./internal/core/activation ./internal/setup ./cmd/ghostchrome-mcp ./internal/surface/mcp ./internal/surface/cli`.
Run `python3 -B -m unittest discover -s tools/benchmark -p test_on_demand.py`
to check that the executable path stays fixed across disposable homes.
Follow the [native socket checks](../docs/mcp.md#native-socket-checks) on
macOS and Linux. Verify zero retained descendants
after idle, active request protection and automatic reconnects.
For upgrades, run
`go test -race -count=1 -run 'TestManagedActivationRoundtrip|TestReloadMCPWorkerVerifiesReplacement|TestDemandReloadDrainsActiveCalls' ./internal/setup ./internal/surface/mcp`.
In a disposable home, update during a pending call and verify one receipt,
an unchanged endpoint and client configuration, and a new process running
the requested version. Repeat on a dormant socket and check that it stays idle.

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
