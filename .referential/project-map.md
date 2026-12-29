# Project Map

## Product Shape

`ghostchrome` is a single Go binary for compact browser automation. The target
user is an LLM agent or automation script that needs to inspect a page, receive
small output with stable refs such as `@1`, and then interact through follow-up
commands.

The project optimizes for:

- Small token output from filtered accessibility extraction.
- Fast warm loops through persistent Chrome attachment.
- A CLI-first interface, with MCP and SDK surfaces layered on top.
- No Node runtime dependency for the core binary.

## Top-Level Directories

| Path | Role |
|---|---|
| `cmd/` | Main packages only: `ghostchrome/` and `ghostchrome-mcp/`. |
| `skillbundle.go` | Repo-root package owning the `//go:embed` of the agent skill. |
| `internal/surface/cli/` | Cobra commands. One file per command. Keep command files thin. |
| `internal/core/engine/` | Shared browser, CDP, extraction, interaction, network, and state logic. |
| `internal/core/scenario/` | Validated steps, read-only checks, bounded evidence, isolated Chromium pool, optional loopback WebDriver and BiDi. |
| `internal/setup/` | Installation, transports, embedded skill bundle, diagnostics. |
| `internal/compat/playwright/` | Playwright CLI config schema and value rules. |
| `internal/ops/` | Canonical operation catalog; `internal/ops/gen` renders every surface registration from it. |
| `contracts/` | Generated command/op contract consumed by SDK coverage tests. |
| `tools/deploy/` | Deployment helpers: `chrome/` (Ubuntu + Chrome + ghostchrome image, see `docs/cdp.md`) and `searxng/`. |
| `.local/` | Ignored binaries, browser captures, and scratch notes. |
| `docs/` | Human documentation for architecture, CLI, MCP, anti-bot, fast path, recipes. |
| `sdk/typescript/` | TypeScript JSONL agent client, Bun-based tests/build. |
| `sdk/python/` | Python JSONL agent client, stdlib runtime and unittest tests. |
| `sdk/examples/` | End-to-end SDK examples. |
| `tools/benchmark/` | Benchmark fixtures, runner, and result docs. |
| `recipes/<site>/` | Private site scrapers. Gitignored, built only with `-tags recipes`. |
| `sdk/npm/` | Six versioned npm distribution manifests (`@ghostchrome/cli` + 5 platforms), published only when `NPM_TOKEN` is set. |
| `sdk/launcher/` | GitHub launcher, the root `package.json` bin: `bunx github:dev-toolings/ghostchrome` downloads, verifies and caches the release binary. |
| `.claude/skills/ghostchrome/` | Embedded agent skill bundled into the binary. |

## Engine Responsibilities

The main `internal/core/engine/` split is:

- Browser lifecycle: `internal/core/engine/browser.go`, session/context/profile helpers.
- Navigation and waiting: `internal/core/engine/navigator.go`, `internal/core/engine/wait.go`,
  `internal/core/engine/locator_wait.go`.
- Extraction: `internal/core/engine/extractor.go` queries scoped AX subtrees
  with a full-tree fallback. `extraction_tree.go` decodes the fields used for
  snapshots and refs. `action_watch.go` and `mutation.go` coordinate the
  quiet-action wait and post-action diff. `bound_refs.go` scopes opt-in
  references to a snapshot and backend node.
- Frames: `internal/core/engine/frames.go`, shared discovery through closed shadow
  roots and CDP session routing for same-process and out-of-process frames.
- Interaction: `internal/core/engine/interactor.go` handles form edits and
  selection. `pointer_target.go` samples stability and checks the target before
  mouse down. Clipboard and raw mouse live in `internal/core/interact/`.
- Observation: `internal/core/engine/errors.go`, `internal/core/engine/observer.go`, network tracker,
  capture, intercept; HAR and traces live in `internal/core/artifact/`.
- Page reports: `internal/core/engine/preview.go`, perf, screenshots, PDF;
  numbered annotations live in `internal/core/overlay/`.
- Safety and stealth: `internal/core/policy/`, `internal/core/vault/`,
  `internal/core/engine/stealth.go`, `internal/core/antibot/`.
- Protocol surfaces: `internal/surface/cli/`, `internal/surface/mcp/`,
  `internal/surface/ai/`, orchestrated through `internal/runtime/`.
- Standalone MCP resolves the optional Headless Shell path in
  `cmd/ghostchrome-mcp/main.go`. `internal/surface/mcp/server.go` selects
  interactive launch settings. The runtime keeps action refs without the
  extraction tree. Private attached tabs use in-memory state in `browser.go`.
- On-demand MCP uses `internal/setup/activation.go` for installation,
  `internal/core/activation/` for sockets and diagnostics, and
  `internal/surface/mcp/demand.go` for per-session ownership.
  `internal/setup/activation_upgrade.go` handles upgrades through both
  `setup --mode mcp` and `scripts/install.sh` without changing the user socket.

## Command Groups

The Cobra root groups commands into these families:

| Group | Examples |
|---|---|
| Session | `serve`, `login`, `import-profile`, `extensions`, `ps`, `gc` |
| Navigate | `navigate`, `back`, `forward`, `scroll`, `viewport`, `tabs` |
| Observe | `extract`, `preview`, `eval`, `errors`, `capture`, `screenshot`, `perf` |
| Interact | `click`, `type`, `press`, `hover`, `select`, `fill-form`, `upload`, `drag` |
| Wait | `waitfor`, `wait-port`, `wait-url` |
| State | `cookies`, `storage`, `intercept`, `assert`, `batch`, trace commands |
| Utility | `doctor`, `init-script`, `dashboard`, `mcp` |
| Recipes | `linkedin`, `leboncoin`, `autoscout24`, `cars-listings` |

## Operation Surfaces

`internal/ops/ops.go` names three live surfaces:

- `jsonl`: `internal/runtime` dispatch table (`runtime.Ops()`), driven by the
  `internal/surface/cli/agent.go` stdio loop; also the SDK method coverage set.
- `mcp`: `internal/surface/mcp/tools_gen.go` registered MCP tools (`mcp.Tools()`).
- `ai`: `internal/surface/ai/tools_gen.go` provider tool specs (`ai.ToolSpecs()`).

All three registration tables are generated from `ops.Catalog()`; only the
handler bodies are hand-written.

Intentional divergences exist. Do not treat them as drift without checking the
catalog comments:

- `snapshot` is MCP-only because it bundles navigate, extract, and errors.
  `internal/surface/mcp/tools.go` renders compact JSON. The text tree in
  `internal/surface/mcp/snapshot_text.go` uses the same browser refs.
  The opt-in HTML read uses `internal/core/engine/html_text.go` independently
  of browser state.
  `internal/core/engine/preview.go` projects the active observer history once.
- `done` is AI-only and has no CDP side effect.
- `wait_for` is MCP-only, while JSONL uses `wait`.
- `fill`, `init`, and `close` are JSONL-only lifecycle/convenience ops.
- `errors` and `url` are JSONL/AI only because MCP covers them through
  `snapshot`.
- `screenshot` is JSONL/MCP, not AI.

## Data Shape Rules

The op catalog defines names, args, summaries, and surface exposure. It does not
define every runtime result shape.

SDK result types must follow live binary measurements. Known examples captured
in current docs:

- `extract.stats` uses `total_nodes`, `filtered_nodes`, and
  `interactive_count`.
- `errors` returns a top-level array.
- Empty-result ops omit `result`.

