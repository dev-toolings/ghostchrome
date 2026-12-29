# Changelog

All notable changes to ghostchrome are documented here. The format is based on
[Keep a Changelog](https://keepachangelog.com/); the project follows SemVer.

## [Unreleased]

## [0.13.1] - 2026-12-29

### Fixed
- Upgrade a managed on-demand MCP server in place with `setup --mode mcp`
  or the release installer. A running worker finishes its calls and reloads
  the new binary. An idle socket stays dormant. Client settings, the endpoint
  and credentials stay in place. Take a new snapshot after a worker restarts.

## [0.13.0] - 2026-12-29

### Added
- MCP snapshots accept `format: "text"` for a smaller interactive tree with
  inline refs, control state and diagnostics. The default stays JSON.
- Read HTML text with `source: "html"` and a URL without launching Chrome,
  running scripts or replacing the current tab and its references.
- Set `GHOSTCHROME_HEADLESS_SHELL` to a local executable for isolated
  interactive sessions in the standalone MCP server.

### Changed
- Reuse pointer stability checks during form edits and observe quiet type
  and select actions before taking their single accessibility snapshot.
- Text waits can complete on a DOM mutation between visibility checks.
- Isolated headless MCP launches favor smaller V8 heaps. Private attached
  tabs retain action refs in memory without writing the CLI session cache.
- Flatten accessibility wrappers directly into the output tree and reuse
  browser session settings across navigations.

### Fixed
- Preserve managed client options and per-tool approvals when reinstalling
  the MCP server at the same path with `ghostchrome setup --mode mcp`.
- Request site isolation on headless launches so that Chrome Headless Shell
  uses separate renderers for cross-site frames.
- Recheck the target after moving the mouse over a visible control so a
  button that shifts on hover can be clicked at its new position.

## [0.12.0] - 2026-12-27

### Added
- Run the standalone MCP server on demand with a user socket managed by
  launchd or systemd. The same 21 tools work over authenticated loopback
  Streamable HTTP. Existing stdio registrations remain available.
- Share one worker across agents. Each interactive session gets its own
  temporary Chrome profile and references. Independent scenarios use fresh
  browser contexts in a shared pool with up to ten concurrent scenarios.
- Inspect the worker with `ps` and reclaim idle sessions with `gc` in either
  binary. These commands do not start a worker or browser.
- Compare cold and warm calls, parallel clients, real idle deadlines,
  cancellation and reconnects with the on-demand benchmark scripts.

## [0.11.0] - 2026-12-27

### Added
- Run `scenario` over MCP, JSONL or either typed SDK. Each run has an
  isolated browser context by default, explicit assertions and a bounded
  failure report. Interactive use requires `current: true`.
- Run suites with `ghostchrome test`. Import recordings, supply parameters,
  split cases across workers and shards, and produce JSON, JUnit and
  optional masked layouts. Firefox and WebKitGTK drivers are opt-in.
- Request `bound_refs` on MCP snapshots or JSONL extraction to scope refs
  to the observed node and snapshot.

### Changed
- A read-only MCP snapshot uses a single target metadata read for liveness,
  page details and refs. Scoped extractions persist refs without caching a
  partial page as a full extraction.
- Enable accessibility once per CDP session and decode only the tree fields
  used for snapshots. Computed names, properties and frame refs are preserved.
- Check CSS and test ID assertions in a single Chromium evaluation. Selector
  counts and text waits return scalar values instead of holding DOM handles.

### Fixed
- Clear stale references on navigation and release unused locator handles.
- Release the remote object for each scoped extraction. A missing selector
  no longer consumes the deadline of other conditions in `waitfor`.
- Release the CDP objects for a ref, locator or frame together when its
  last handle is discarded. Other users of the same node keep their handles.
- Start the recorder's event loop immediately, stop listeners and timers on
  exit, suppress the duplicate activation after Enter, and omit password
  values and URL query strings.

## [0.10.0] - 2026-12-27

### Added
- MCP `snapshot` accepts `compact: true` to return refs inline and list only
  failed requests. The default response and JSONL protocol are unchanged.

### Changed
- Scoped snapshots query the selected accessibility subtree first. They keep
  frame routing and fall back to full-tree filtering when needed.
- Quiet ref actions wait for delayed changes before their single extraction.
  Clicks reuse lifecycle events, and intercepted links can finish as soon as
  the page handles the click and updates its DOM.
- Visible stationary controls use the current frame for the first stability
  sample. Chrome still checks for clipping and verifies the pointer target.
- MCP sessions coordinate cold starts per profile, reuse a single target
  probe on healthy tabs and read bounded event history once per snapshot.
- CI checks CDP call counts, observer allocations, cleanup and snapshot size.

### Fixed
- OAuth popups that close while acknowledging a click return to the opener
  without repeating the action. Closing a CDP session clears its click hints.
- Pointer actions release the remote hit-test node after each check. Canceling
  an action during observer setup still lets the client detach its listeners.

## [0.9.3] - 2026-12-27

### Fixed
- When MCP clients exit in quick succession, the last client can now quit
  their dedicated Chrome even if an earlier tab runs a slow pagehide handler.
  Ghostchrome waits for Chrome to confirm each requested tab closure before
  handing off the profile. Tabs owned by other clients stay open.

## [0.9.2] - 2026-12-26

This tag did not publish release assets. Version 0.9.3 includes the fixes below.

### Fixed
- MCP snapshots now report network activity from the active tab without
  retaining response bodies, headers or POST data. Explicit network capture
  and the JSONL event stream keep their existing behavior.
- Repeated navigation reuses a single dialog handler per CDP session. Closing
  a target releases its listeners, cached CDP arguments and snapshot refs,
  including when Chrome closes a background tab outside MCP.
- An attached MCP server closes only the tabs it created when its session
  ends. Other clients can keep using a shared Chrome after the original
  launcher exits. The last client checks for other users before quitting it.

## [0.9.1] - 2026-12-22

### Changed
- A visible Chrome launched by ghostchrome keeps its own user agent, Client
  Hints, language, screen and window size. The fixed profile (Chrome 135,
  1440x900, DNT), and Rod's default device on popups (Chrome 114, English),
  contradicted the real browser. Headless keeps it, and
  `emulate` still sets a viewport on request.
- The installer and `ghostchrome setup` no longer turn stealth on for MCP. The
  shell installer does not modify an existing client entry: remove
  `GHOSTCHROME_STEALTH` from it to get the new default. `ghostchrome setup`
  rewrites the entry it manages, without `--stealth`.

### Fixed
- `Accept-Language` no longer carries duplicated weights (`fr;q=0.9;q=0.9`),
  and `navigator.languages` no longer contains them.
- Sign-in popups (OAuth, Google Identity Services): when the popup closes
  itself after consent, MCP and the JSONL agent return to the page that opened
  it. MCP used to continue on a new blank tab, and JSONL kept the closed page.
- A click or Enter that closes its own popup is no longer reported as a failed
  action.
- MCP says when an action moved to a popup or back to its opener, and a
  snapshot reports a popup that opened after the click had returned.
- Installer: upgrading over an existing installation failed with `existing
  unmanaged skill` as soon as a release changed the skill, after the binary had
  already been replaced. A skill that is still the one the previous install
  recorded is now replaced, and every refusal happens before the first change.
- Installer: under bash 3.2, the system bash of macOS, the manifest listed the
  selected clients as one name (`claude","codex`), so `setup status` reported
  no skill and no MCP registration. The list is now built the same way under
  every bash version.

## [0.9.0] - 2026-12-10

### Changed
- `ghostchrome-mcp` follows Playwright MCP defaults: a visible Chrome where a
  display exists and a persistent `mcp` profile, so a login survives
  restarts. `GHOSTCHROME_HEADLESS=true` hides Chrome; `GHOSTCHROME_ISOLATED=true`
  restores a throwaway profile.
- Several `ghostchrome-mcp` servers share one persistent profile: the first
  launches Chrome, the others join it and work in a window of their own with
  the same logins. The owner keeps Chrome while a guest is attached, a guest
  closes only its own tab, and a guest relaunches on the profile when the
  owner's session ends. A profile held by a Chrome that cannot be joined fails
  with an actionable `profile is already in use` error.

### Fixed
- MCP: a visible Chrome stayed open for as long as the agent session lived.
  Closing the tabs an agent had opened left the first blank tab (or, on macOS,
  a Chrome with no window) behind, and the idle reaper never released a visible
  Chrome. The Chrome a server launched now quits with its last page: when
  `tabs` `close` leaves no tab showing a page, and when a visible Chrome is idle
  in that state. It relaunches on the next call. Pages in use, attached Chromes
  and a Chrome another session works in are left alone.
- macOS: `Headless` launched a visible Chrome. Rod's `HeadlessNew(false)`
  deleted the legacy `--headless` flag set just before it.
- MCP: the idle reaper released Chrome right after any tool call longer than
  the idle timeout, because the idle clock started when the call began. A
  temporary profile lost its logins.
- MCP: a tool call had no deadline, so a rod wait that never resolved (for
  example `Element.WaitInteractable`) held the server lock and froze every
  queued call. Calls now run under a 2-minute budget.
- `click`, `dblclick`, `hover` and the select-all click of `type` no longer wait
  for the whole call budget on an element drawn under its own `::before` or
  `::after` layer (a card with a pseudo-element hover layer). Rod reported such
  an element covered by a `CSSPseudoElement` and retried without a deadline;
  its verdict is now checked against ghostchrome's own hit test, and a real
  cover is reported after 2 seconds with the covering element named.
- `tabs`: a tab the agent did not open (opened by the user or a sign-in flow)
  became unusable once listed. Listing attached it through a browser clone
  bounded to 250 ms and rod cached the page with that context, so `switch`,
  `close` and every later call on it failed with `context deadline exceeded`,
  and the MCP liveness probe replaced it with a blank tab. `tabs list` now reads
  `Target.getTargets` without attaching.
- Persistent profiles: a `SingletonLock` written under an older hostname was
  taken for another machine's, never cleared, and the profile refused with
  `profile is locked by another host` for good. A laptop's hostname follows its
  network (`macbook-pro.home`, then `mac1.home`). A lock now counts as another
  machine's only on a network filesystem, unless its PID is a live local process
  on that profile: on a local disk a dead owner is cleared and a live one joined.

## [0.8.4] - 2026-12-08

### Security
- Go toolchain 1.27.4 (GO-2026-6859 in `net/http`; 1.27.3 already covered
  GO-2026-6809 and the compromised eMudhra intermediates).
- `github.com/klauspost/compress` 1.20.2 (GO-2026-6865, panic on two-block
  frames) and `github.com/andybalholm/brotli` 1.2.7 (GO-2026-6888), both
  reachable through `sites.Replay`.
- `github.com/mark3labs/mcp-go` 1.8.0 (GO-2026-6911, SSRF and credential
  leak through unvalidated redirects; not called by ghostchrome).
- CVE floors from October 2026 for Bun, certifi, uv, pip and the base images.

### Fixed
- Cross-origin widget frames (for example Turnstile) are routed to their own
  CDP sessions, so scoped snapshots and refs reach elements inside them.
- Passive challenge and observation scans read markup through bounded CDP DOM
  calls instead of Rod's page JavaScript selectors. Page scripts that prevent
  selector resolution no longer stall an otherwise completed navigation.

## [0.8.3] - 2026-10-19

### Changed
- The MCP server releases an idle Chrome after 5 minutes instead of 15
  (`GHOSTCHROME_IDLE_TIMEOUT` still overrides it).
- CI and the security audit run on pushes and pull requests to `main` only;
  `develop` and feature branches are validated locally.

## [0.8.2] - 2026-10-19

### Fixed
- The MCP server (`ghostchrome-mcp` and `ghostchrome mcp`) launches Chrome on
  the first tool call instead of at startup. Before, every agent session that
  loaded the server held an unused Chrome (about 180 MB) for the 15-minute
  idle window. `GHOSTCHROME_MCP_PREWARM=1` restores the startup prewarm;
  `GHOSTCHROME_MCP_LAZY=0` still requests it, and `GHOSTCHROME_MCP_LAZY=1` is
  now the default behavior.

## [0.8.1] - 2026-10-19

### Added
- MCP `network` tool: reloads the current page (or navigates to `url`) while
  recording every request from the first one, and returns them in start order
  with method, status, duration and the application call stack that issued
  each. Duplicates are grouped by method and URL with their distinct callers.
  Headers, cookies and bodies are never returned; sensitive query values are
  redacted.

### Changed
- Dependabot opens its pull requests against `develop`.
- Dependencies: Go minor updates, GitHub Actions, the `golang:1.27-bookworm`
  and `ubuntu:26.04` bases of the Chrome image, and TypeScript 7 for the SDK.

### Fixed
- Page cleanup now confirms each tab is gone before counting it, and reports
  the tabs still open. Before, a slow close could leave a tab behind while the
  daemon counted the next tick as activity.
- The TypeScript SDK configuration builds with TypeScript 7.
- README: `claude mcp add -e GHOSTCHROME_CONNECT=auto` registers the variable
  with the server instead of the `claude` command.
- MCP and `preview` JSON no longer copy `data:` URLs verbatim into network and
  error entries: they are elided to the media type plus the payload length
  (`data:image/svg+xml;charset=utf8,[10234 chars]`). Other URLs are untouched.

## [0.8.0] - 2026-10-10

### Added
- Run ghostchrome from GitHub with no install: `bunx github:dev-toolings/ghostchrome
  <command>` (or `mcp`) downloads the release binary for the platform, checks
  it against `checksums.txt` and caches it under `~/.ghostchrome/releases/`.
- `tools/deploy/chrome`: an Ubuntu + Chrome + ghostchrome image with MCP, CLI
  and bare-CDP modes, pushed to `ghcr.io/dev-toolings/ghostchrome` by release
  tags. `docs/cdp.md` covers it and attaching to your own Chrome.
- Dependabot for Go modules, GitHub Actions, Bun and the Docker base image.
- `tools/benchmark/cdp_modes.py` measures loop latency per connection mode
  (daemon, attach, MCP, Docker, launcher); CI reruns it in the Docker job.
  Results: `tools/benchmark/results-cdp-modes.md`.
- The Chrome image has a mode-aware healthcheck (green in `cdp`, MCP and CLI
  modes) and `CDP_RELAY=0` for host-network runs.
- Page cleanup when an agent stops browsing. A Chrome ghostchrome owns (daemon,
  MCP) sends its pages back to `about:blank` after 5 minutes without a command
  (`GHOSTCHROME_PAGE_IDLE_TIMEOUT`, `0` disables) and stays warm; CLI commands
  on the implicit `default` session now refresh its lease, so clicks and evals
  count as activity.

### Changed
- Release tags run the full CI suite and publish only when it passes.
- In a Chrome you attach to (`--connect <url>`, `attach`, `mcp --connect`, the
  JSONL agent), ghostchrome no longer drives one of your tabs. It opens its own
  tab in a new window and closes it on `close`, `sessions stop`, process exit,
  or MCP page idle; `--tab <index>` still targets an existing tab. Tabs opened
  for `--connect=auto` and attach-fresh also get their own window: a background
  tab is hidden, where Chrome pauses `requestAnimationFrame` and clicks hung.
- Drop the macOS CI jobs for now. Darwin release binaries are still
  cross-compiled from Linux, but no CI job tests them.
- Upgrade `mcp-go` to v1.2.1 and bump Go dependencies (`x/net`, `x/crypto`,
  `tls-client`, `modernc.org/sqlite`). With mcp-go v1, closing the MCP
  server's stdin cancels tool calls still in flight.
- A missing `NPM_TOKEN` or `PYPI_TOKEN` now shows as a release warning
  instead of a silent skip.

### Fixed
- Resolve `--connect` (and `GHOSTCHROME_CONNECT`, the JSONL agent and sessions)
  through `/json/version` when it is `http(s)://host:port` or a bare
  `ws(s)://host:port`, instead of failing with `websocket bad handshake: 404`.
  Full `ws://.../devtools/browser/<id>` URLs and `auto` are unchanged, CDP
  headers are sent on the lookup, and session state stays keyed by the URL as
  given so it survives a Chrome restart.
- Make a selector-scoped `extract` (and the MCP `snapshot` with `selector`)
  replace the ref table. Its refs restart at `@1` inside the subtree but were
  resolved against the previous full-page table, so `click @N` could hit a
  different element (a login submit opened a select instead). The scoped tree
  never becomes the cached full-page extraction.
- Sweep Rod temporary profiles left in `/tmp` by a Chrome whose owner was
  SIGKILLed (OOM, a client killing its MCP server) when an MCP server starts.
  Only profiles whose `SingletonLock` names this host and a dead PID are
  removed; each leak cost 3 to 35 MB of often RAM-backed `/tmp`.
- Cap the `stable` wait strategy at 10 s (or the remaining page deadline) and
  return best effort. Rod's `WaitStable` had no deadline, so a page that never
  goes quiet (a Next.js dev server's HMR socket, polling, a ticking clock) made
  `snapshot`/`navigate` with `wait=stable` hang indefinitely. The anti-bot
  post-challenge settle uses the same bounded wait.
- Stop passing Chromium `--ignore-certificate-errors` whenever a proxy is set.
  TLS verification now stays on unless the new `IgnoreCertErrors` launcher
  option asks for it.
- Bind `GHOSTCHROME_POLICY` in the standalone `ghostchrome-mcp` server, which
  ignored it and allowed every action. An unreadable policy now stops startup.
- Bound the `extract`/`snapshot` selector lookup to its own 500 ms budget so a
  selector that matches nothing fails at once instead of inheriting the page
  deadline and blocking for minutes.
- Scope a selector to the DOM subtree of its first match, so a wrapper with no
  accessibility node of its own (a Next.js root, a Tailwind div) returns the
  named nodes it contains instead of failing, and a scoped extraction actually
  returns that subtree.
- Report an unusable selector as a `warnings` entry on a full-page extraction
  rather than an error, so the page status, console errors and network survive
  a bad selector.

## [0.7.1] - 2026-09-08

### Fixed
- Audit the Bun workspace from its frozen lockfile instead of attempting npm
  and Yarn installs of platform-specific distribution packages.
- Run the complete CI suite on development branches and release tags, including
  browser integration and TypeScript/Python SDK validation.
- Preserve LF line endings at checkout so generated-file freshness checks pass
  on Windows without weakening their byte-for-byte comparison.
- Synchronize the profile-lock test with its child process instead of assuming
  a 300 ms sleep outlasts Windows process inspection.
- Use launcher-owned temporary Chrome profiles in runtime regression tests so
  shutdown finishes before profile cleanup.
- Document the intentional trusted-operator URL boundary at the two FastFetch
  request sites flagged by the SSRF linter.


## [0.7.0] - 2026-09-08

### Changed
- Group benchmarks and deployment helpers under `tools/`, examples and npm
  distribution sources under `sdk/`, and architecture reports under `docs/`.
- Build local executables under `.local/bin/` and keep captures and scratch
  notes in the ignored `.local/` directory.
- Document module ownership and require agents to keep project references current.

### Added
- **MCP `emulate` tool** : device emulation is now reachable from the MCP
  surface, not only the CLI. It takes a preset (`iphone-14-pro-max`, `pixel-7`,
  `ipad`, ...) or explicit `width`/`height`/`device_scale_factor`/`mobile`/
  `touch`/`user_agent`/`color_scheme`, and `reset: true` returns to a plain
  desktop tab. Until now an MCP agent had no way to change the viewport, so a
  mobile shell gated on a width breakpoint or `pointer: coarse` could not be
  tested at all: the page was always 1920x1080 with a fine pointer. The server
  holds the profile and replays it whenever it binds a new page (tab switch,
  popup, crash relaunch), because CDP emulation overrides die with the target.
- **MCP `swipe` tool** : a real single-finger touch gesture
  (`touchstart` → N × `touchmove` → `touchend`) between two viewport
  coordinates, via `Input.dispatchTouchEvent`. `drag` synthesizes mouse events,
  which a touch-only handler in a mobile drawer, carousel, or pull-to-refresh
  never receives. Touch emulation is enabled on demand so a swipe is never
  silently discarded.
- **`engine.SwipeTouch` / `TapTouch` / `EnsureTouchEmulation` /
  `ApplyEmulationProfile`** : the touch and emulation primitives behind the two
  tools. `ApplyEmulationProfile` differs from the additive
  `ApplyEmulationState`: it also turns touch emulation *off* when the profile
  asks for it, so going back to a desktop profile really restores
  `pointer: fine`.

### Fixed
- Enforce navigation policy before opening a new tab and reject init-script
  removal paths outside the script directory. Installed scripts now run before
  document scripts and remain registered across navigations.
- Mask configured secrets in JSONL payloads and saved snapshot artifacts.
- Merge independent session-state updates under a file lock and serialize MCP
  emulation updates to preserve concurrent changes.
- Preserve pre-init dialog policies and retained console/network errors. Reject
  malformed JSONL arguments and report post-action snapshot failures as
  non-retryable errors instead of claiming that the page is unchanged.
- Refresh command snapshots at the requested extraction level, including DOM
  changes at the same URL. Always dispose the TypeScript transport after close.
- **`--stealth` no longer hides an emulated touchscreen** : the stealth patch
  pinned `navigator.maxTouchPoints` to 0 on every new document, overwriting the
  value `Emulation.setTouchEmulationEnabled` installs. An emulated iPhone
  therefore claimed `pointer: coarse` while reporting zero touch points, and a
  mobile web app feature-detecting on `maxTouchPoints` kept its desktop shell.
  The pin is gone: a headless desktop Chrome already reports 0 on its own, and
  the contradiction was a stronger bot signal than the real number.

## [0.5.0] : 2026-08-12

### Fixed
- **Viewport and emulation no longer reset between commands** : CDP emulation
  overrides live in the DevTools session, not in the page, so Chrome dropped
  them as soon as a CLI process exited. Against the persistent daemon that made
  `ghostchrome viewport 390 844` a no-op for every following command: the page
  snapped back to the daemon window size (1280x800) and a "mobile" screenshot
  was really a desktop one. Managed sessions (the implicit daemon and
  `-s <name>`) now persist the requested profile (viewport, DPR, mobile, touch,
  UA, color-scheme, timezone) in their session state and replay it on attach.
  A Chrome you attached to yourself with `--connect` / `--connect=auto` is left
  untouched, as the runtime policy requires.
- **Non-touch device presets** : `emulate --device desktop` (and every other
  preset with `touch: false`) failed with `Touch points must be between 1 and
  16`: `maxTouchPoints` was sent while disabling touch emulation, which Chrome
  rejects. The field is now only sent when enabling.
- **Stale `SingletonLock` no longer bricks a session** : a Chrome that was
  killed rather than closed (`sessions stop`, crash, reboot) left its lock in
  the profile, and every later spawn aborted with "Failed to create
  SingletonLock: File exists". Session spawn now removes the lock when its
  owning PID is gone; a live owner, or a lock written by another host, is never
  touched.

### Added
- **`emulate --reset`** : drops every emulation override (viewport, touch, UA,
  color-scheme, timezone) on the page and clears the session's persisted
  profile, back to a plain un-emulated tab.

## [0.4.0] : 2026-07-20

### Added
- **Opt-in daemon idle shutdown** : set `GHOSTCHROME_IDLE_TIMEOUT` (a Go
  duration like `30m`, or bare seconds) and a `serve` daemon exits after that
  long with no browser activity (tracked via the CDP target set). Off by
  default, so the persistent-daemon runtime policy is unchanged; bounds the
  disk/RAM growth of a forgotten daemon.
- **`profiles gc`** : reclaim stale Chrome profiles. Dry-run by default; only
  targets profiles that are not the `default` daemon profile, not backing a
  live session, and idle past `--older-than` (default 168h). Delete with
  `--yes`. Login profiles still in rotation are preserved by the idle gate.

### Changed
- **Static binaries** : release and local (`just install`) builds now set
  `CGO_ENABLED=0`, producing a truly statically linked binary (no libc/ld
  dependency), matching the "single static Go binary" promise. Local builds
  also stamp the real version via `-X main.version` instead of `dev`.
- **Version coherence** : all in-repo package manifests (npm CLI + platform
  packages, TypeScript SDK, Python SDK) and the docs now report `0.3.0`,
  removing the prior `0.1.0`/`0.2.0`/`0.3.0` drift. Release CI now also builds
  and publishes the typed SDKs (`@ghostchrome/sdk`, PyPI `ghostchrome`) on tag,
  gated on `NPM_TOKEN`/`PYPI_TOKEN`.

### Fixed
- **JSONL/SDK extract payload no longer duplicates subtrees** : the `agent`
  JSONL protocol (and `extract --json` / MCP) serialized every interactive
  node's full `children` subtree twice: once in `nodes` and again inside each
  `refs` entry. `ExtractionResult` now strips `children` from `refs` on the
  wire (the in-memory struct is untouched, so `ExtractionForRef` still works),
  turning `refs` into a flat index. Measured ~15% smaller extract JSON
  (~8k fewer tokens) on a rich page; the SDK's `RefEntry` type already assumed
  this shape.
- **MCP tool-count comment** : the package doc claimed "11 essential tools"
  while 16 are registered; corrected to match reality.
- **TypeScript SDK repository URL** pointed at a non-existent
  `ghostchrome/ghostchrome`; fixed to `dev-toolings/ghostchrome`.
- **MCP survives Chrome death** : the MCP server held its browser/page
  singleton forever without re-validating it: when Chrome crashed, every
  tool call failed with `context deadline exceeded` until the server was
  restarted by hand. `ensurePageLocked` now pings the browser (cheap
  `Browser.getVersion`, 2s bound) before reuse; on a dead Chrome it tears
  down all per-browser state (snapshot/refs included) and relaunches a
  fresh browser transparently. If the relaunch itself fails, the tool
  returns an explicit `chrome process died and could not be relaunched`
  error instead of the opaque timeout.

## [0.3.0] : 2026-06-11

### Added
- **Bundled agent skill** : the Claude Code skill is embedded in the binary and
  installed globally to `~/.claude/skills/ghostchrome/` by the installer
  (`ghostchrome skills install/remove/status`); `uninstall` removes it.
- **Profile/disk management** : `profiles list` (sorted by size) and
  `profiles rm <name...>` to reclaim disk; `--purge` on `sessions stop`/
  `kill-all` deletes the profile with the session.
- **`ghostchrome uninstall [--purge] [--yes]`** : stops sessions, removes the
  binary + bundled skill, and with `--purge` the data dirs.

### Fixed
- **Robust session/process lifecycle** : stealth is best-effort with its own
  bounded context (no more `stealth: context canceled` abort on heavy sites);
  `serve` self-exits when its Chrome dies; respawn/prune/stop kill only a PID
  verified (by exact `serve --port <p> --user-profile <name>` tokens, per
  platform) to be this session : no orphan browsers, no subprocess pile-up.

## [0.1.0] : 2026-06-11

First release of the project. Single static Go binary that drives Chrome over
CDP for LLM agents.

### Added
- **Managed sessions (`-s` / `--session`)** : playwright-cli `-s` parity. A named
  session auto-spawns a persistent Chrome on first use (bound to a disk profile of
  the same name, cookies persist), reuses it : including the active tab : across
  calls, and needs no `ws://` URL. `$GHOSTCHROME_SESSION` sets the default; manage
  with `ghostchrome sessions list | stop <name> | kill-all`. `goto` added as an
  alias of `navigate`.
- **bun/npm install** : `bun install -g @ghostchrome/cli` (or npm). A meta package
  resolves the prebuilt Go binary for the host platform via os/cpu-gated
  optionalDependencies (no postinstall, bun-compatible). Published by CI on tag.
- **playwright-cli parity verbs**: `reload`, `dblclick @ref`, `check`/`uncheck @ref`
  (idempotent checkbox/radio), `tabs new [url]`, and `type --submit` (press Enter
  after typing). Wired across the CLI, the JSONL `agent` op surface, and both SDKs.
- Install docs aligned with `@playwright/cli`: one-line install + one-line
  `claude mcp add` agent wiring.

### Fixed
- engine: release `ProviderFunc` cleanup in `Browser.Close` (and on connect
  failure) : provider-provisioned Chrome was leaked.
- engine: write session state atomically (temp file + rename) to survive a
  crash mid-write.
- engine: strip credentials from the Chrome `--proxy-server` flag (auth via CDP).
- engine/mcp: `wait_for` is now cancellable via context instead of blocking
  sleeps that ignored client disconnects.
- cmd/agent: surface `extract` arg-parse errors; log stdout write failures;
  fill form fields in deterministic `@ref` order (was Go-map-random).
- ops: catalog the 5 MCP tools (`drag`, `fill_form`, `hover`, `tabs`, `upload`)
  that had drifted out of the parity guard, so `contracts/commands.json` matches
  the 16 tools the MCP server actually registers.
- sdk(ts): escalate `SIGTERM` → `SIGKILL` on dispose; default per-op timeout 30s.
- sdk(py): read agent stdout line-buffered instead of byte-by-byte.

### Core
- Single static Go binary that drives Chrome over CDP (via Rod) and returns
  compact, token-efficient output for LLM agents.
- Filtered accessibility extraction with stable `@ref` ids; three levels
  (`skeleton`, `content`, `full`).
- `preview` page-health report, `extract`, `errors`, `eval`, `screenshot`,
  interaction ops (`click`/`type`/`select`/`hover`/`press`), `serve`, and
  `--connect=auto` zero-spawn attach.
- Stealth patches, cookie-banner auto-dismiss, persistent profiles, encrypted
  state vault, domain policy, and a live monitoring dashboard.

### Agent surfaces
- **MCP server** (`ghostchrome mcp`) : 16 tools, a drop-in replacement for
  `@playwright/mcp`; standalone `ghostchrome-mcp` binary also shipped.
- **JSONL `agent` loop** : persistent stdin/stdout op protocol.
- **Canonical ops catalog** (`internal/ops`) as the single source of truth,
  generating `contracts/commands.json`, guarded by a parity test.

### SDKs (in-repo)
- **Python** (`sdk/python`) and **TypeScript** (`sdk/typescript`) typed clients
  that drive the persistent JSONL agent loop. Result types are measured against
  the live binary (`scripts/measure-agent-ops.sh`), not guessed.

### Other
- Opt-in content-boundary fencing for untrusted page text (prompt-injection
  defense) on the `extract` CLI.
- Site scrapers live out of the committed tree and compile in only via
  `go build -tags recipes .`.
- Runnable end-to-end examples under `examples/`.

[0.1.0]: https://github.com/dev-toolings/ghostchrome/releases/tag/v0.1.0
