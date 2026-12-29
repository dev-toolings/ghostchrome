# MCP server reference

ghostchrome ships an MCP (Model Context Protocol) server that exposes the
browser as 21 tools to LLM agents (Claude Code, Codex, Cursor, the
Anthropic Agent SDK, OpenAI Agents SDK, or any other MCP host). One
long-lived Chrome page is shared by interactive calls. Isolated scenarios
use a separate browser created on demand.

Available as a subcommand (`ghostchrome mcp`) or as a standalone binary
(`ghostchrome-mcp`) configured via `GHOSTCHROME_*` environment variables.

- Protocol: **MCP 2025-11-25**
- Transport: **stdio** by default or **Streamable HTTP** on a local user socket
- Tool count: **21**

---

## On-demand MCP

The standalone binary supports macOS with a logged-in launchd GUI domain and
Linux with an active user systemd instance. The OS keeps one IPv4 loopback
socket open. No Ghostchrome worker, proxy or browser needs to run while idle.
Windows and clients without authenticated Streamable HTTP can keep using stdio.

Start from an MCP installation. Choose only clients registered by Ghostchrome
setup. Omit `--clients` to provision the socket alone for a dedicated client.

```bash
ghostchrome-mcp activate --clients claude,codex
ghostchrome-mcp ps
ghostchrome-mcp gc
```

Use `--clients claude,codex,grok` when all three are installed. Activation
accepts the managed stdio command with no arguments or a common `--stealth`.
It preserves Codex tool approvals and refuses conflicting registrations.
New connections use the endpoint. Existing stdio processes keep their pipes
until the host releases them. Do not terminate an active client to switch it.

The endpoint accepts authenticated requests at `http://127.0.0.1:<port>/mcp`.
The host and any Origin header must match the endpoint. The worker accepts
POST and DELETE. It supports the session-based MCP revisions from March,
June and November 2025. It requires a separate initialization and
`Mcp-Session-Id` per logical conversation. Clients that multiplex conversations
on the same MCP session also share its page.

The private directory `~/.ghostchrome/on-demand/` contains `connection.json`,
the separate owner-only bearer token, and worker status while running. Keep
these files private. Codex uses `http_headers_helper` and Claude Code uses
`headersHelper` to obtain the Authorization header via a pipe. Grok reads
`bearer_token_file`. The credential stays out of URLs, service definitions,
client configurations and diagnostics. Do not forward the socket or expose
it on other interfaces. Any process running as the same user can read the
credential. This is a local user boundary.

### Lifetime and ownership

- One worker handles up to 128 simultaneous MCP sessions. Each interactive
  session lazily starts a browser with a temporary profile, independent tabs,
  observations and refs. Isolated `scenario` calls use fresh contexts in a
  dedicated headless browser. Five concurrent calls can share it. A sixth
  concurrent call can start a second test browser for up to five more calls.
  Its idle contexts are disposed immediately and its browser becomes eligible
  for collection after at most 30 seconds of inactivity.
- A session with no dispatched tools expires after 30 seconds. Discovery
  and pings do not extend the deadline. After tool use the default is five
  minutes from completion. Calls in flight and visible nonblank pages prevent
  automatic collection. Explicit DELETE cancels only that session's tools.
- After the last lease ends the worker drains HTTP responses and releases
  its browsers. A later call with a valid session handle starts fresh through
  the OS socket. Cookies, tabs, pending work and refs cannot survive a cold
  wake. Take another snapshot and verify state before acting. Never replay
  a write just because the transport disconnected.
- Set `GHOSTCHROME_HEADLESS=true` at activation for unattended work.
  `GHOSTCHROME_IDLE_TIMEOUT` controls the post-tool lease (a Go duration or
  seconds, `0` or `off` disables this expiry). Setup also records the policy
  path, tool timeout, stealth setting and optional
  [Headless Shell path](#chrome-headless-shell) when supplied. Attached browsers,
  named profiles and shell proxies require stdio. Do not use the on-demand
  endpoint for a login that must persist.

### Diagnostics and removal

`ghostchrome-mcp ps` returns JSON with PID, version, resident KiB, number
of sessions, active requests, last tool completion (UTC) and a reason.
`ghostchrome-mcp gc` also reports the number of sessions collected. It can
release unused discovery sessions early. Used sessions must meet the same
idle deadline and ownership checks as automatic cleanup. Both commands use
a separate Unix socket, never start Chrome and never signal a PID. The CLI
binary exposes the same diagnostics as `ghostchrome ps` and `ghostchrome gc`.
They cover the local on-demand worker only.

When `ps` reports `dormant`, run `ghostchrome-mcp deactivate` before switching
modes, changing the client set or activation settings, or uninstalling. This restores
the managed stdio fields and removes the dedicated user socket. It refuses to
unload a running worker. A `not-configured` result means there is no activation
directory.

### Upgrading an on-demand server

For a managed user installation, run the release installer again. Omit
`--clients` to retain the installed set, including any clients on stdio.

```bash
curl -fsSL https://raw.githubusercontent.com/dev-toolings/ghostchrome/main/scripts/install.sh \
  | bash -s -- --mode mcp
~/.ghostchrome/bin/ghostchrome-mcp --version
~/.ghostchrome/bin/ghostchrome-mcp ps
```

For an active socket, the installer verifies both release binaries and uses
the CLI only during setup. With local builds, run the new CLI's
`setup --mode mcp` with the matching `ghostchrome-mcp` beside it. Keep the
same installation path. The endpoint, credential, service settings and
managed registrations stay in place.

An upgrade leaves a dormant socket asleep. If a different version is running,
setup asks the worker over its private Unix socket to stop accepting work and
finish requests already in progress. For older workers without this route,
setup waits for zero active calls and stops the named user service through
systemd or launchd. It then wakes the socket and checks the new worker's
version. A reload failure is reported separately from the binary installation.
Check `ps` and rerun setup if the old version is still serving.

The same HTTP client can resume with its session handle, but the replacement
starts without tabs, cookies or references. Navigate again and take a fresh
snapshot. Verify any write whose result was interrupted before considering a
retry. Stdio processes remain owned by the client and pick up the new binary
when the client reconnects.

### Native socket checks

Use a local Chrome installation and one executable path accessible to the
user service manager. On macOS, use a stable path outside protected folders
such as Documents. The installed `~/.ghostchrome/bin/ghostchrome-mcp` works
with a release that supports activation. The scripts run that file in place
and create disposable homes, a local fixture and unique socket names.
They never change client registrations or contact the installed endpoint.

```bash
python3 -B tools/benchmark/on_demand.py --binary "$STDIO_BINARY"
python3 -B tools/benchmark/on_demand.py --activated-binary "$MCP_BINARY"
python3 -B tools/benchmark/on_demand.py --activated-binary "$MCP_BINARY" --defaults
python3 -B tools/benchmark/on_demand_isolation.py --binary "$MCP_BINARY"
```

The first pair holds ten clients, samples discovery after 32 seconds, then
times ten cold and warm scenario pairs. It accelerates the post-tool idle
window to one second and allows six seconds for cleanup. Add
`--parallel --idle 8s --pause 15` to both commands to measure a concurrent
batch. An extra untimed navigation samples the live process tree by role.
Summed RSS counts shared pages more than once. CPU samples cover the MCP
processes between the first and second calls, excluding teardown.
`--defaults` checks real idle deadlines, pings and cold wake. The isolation
check exercises ten concurrent clients, bound refs, separate cookies and
network records, cancellation, disconnect, errors and duplicate writes.

## Stdio wire-up

Install ghostchrome (one-time):

```bash
curl -fsSL https://raw.githubusercontent.com/dev-toolings/ghostchrome/main/scripts/install.sh \
  | bash -s -- --mode cli
```

Add it to your agent (one-time):

```bash
# Claude Code (Anthropic)
claude mcp add ghostchrome -- ghostchrome mcp

# Codex (OpenAI)
codex mcp add ghostchrome -- ghostchrome mcp

# Cursor — add to settings.json mcpServers:
#   "ghostchrome": { "command": "ghostchrome", "args": ["mcp"] }
```

A visible Chrome keeps its real identity (user agent, Client Hints, languages,
screen, window size). Leave stealth off for sign-ins: its patches replace some
of these values with fixed ones, and a site can refuse a login over a browser
that contradicts itself.

The flag `--stealth` enables the bundled fingerprint patches + script
blocker. Drop it for plain headless Chrome. All global ghostchrome flags
work with `mcp`:

| Flag | Effect |
|---|---|
| `--connect=auto` | Attach to an existing Chrome on `127.0.0.1:9222-9229` in a fresh tab. Lets multiple agents share one Chrome. |
| `--connect=ws://...` | Attach to a specific Chrome DevTools endpoint: `http(s)://host:port` or `ws(s)://host:port` (resolved through `/json/version`), or a full `ws://.../devtools/browser/<id>`. Same for `GHOSTCHROME_CONNECT`. |
| `--headless=false` | Show a window. Useful for debugging the agent. |
| `--user-profile NAME` | Persist cookies/localStorage under `~/.ghostchrome/profiles/NAME/`. |
| `--proxy http://...` | Route all requests through a proxy (basic auth supported). |
| `--dismiss-cookies` | Auto-dismiss EU/CCPA consent banners on every navigation. |
| `--timeout N` | Per-tool deadline (seconds, default 30). |
| `--block-trackers` | Network-layer block of DataDome, PerimeterX, etc. Auto-on with `--stealth`. |

The standalone `ghostchrome-mcp` binary follows Playwright MCP defaults:

| Variable | Default | Effect |
|---|---|---|
| `GHOSTCHROME_HEADLESS` | `false` on macOS/Windows and on Linux with `DISPLAY`/`WAYLAND_DISPLAY`, `true` otherwise | `true` hides Chrome. A visible Chrome is a live user session: the idle reaper never blanks its pages, and quits it only once no tab shows a page any more (see below). |
| `GHOSTCHROME_PROFILE` | `mcp` | Persistent profile under `~/.ghostchrome/profiles/NAME/`: cookies and logins survive restarts. `agent`/`human` select the output profile, not a directory. |
| `GHOSTCHROME_ISOLATED` | `false` | `true` uses a throwaway profile. Conflicts with an explicit `GHOSTCHROME_PROFILE`. |
| `GHOSTCHROME_HEADLESS_SHELL` | unset | Absolute path to a local `chrome-headless-shell`. Implies headless and isolated mode for interactive tools. |

Several MCP servers can use one profile at the same time, for example one per
agent session. A per-profile startup lock serializes cold starts. The first server to
need it launches Chrome and owns the process, and every later server joins that
Chrome (through the `DevToolsActivePort` file of the profile) and works in a
window of its own. Cookies and logins are shared. Each server tracks the
target IDs of the tabs it creates. A guest or an MCP server attached through
`GHOSTCHROME_CONNECT` keeps its temporary tabs' action references in memory
without writing their trees to the CLI session cache. When Chrome closes a background tab,
the next tool call or idle check confirms that the target is gone before
discarding its cached snapshot and ownership record.

- On shutdown a guest closes its own tabs and disconnects its CDP client.
  Headless guests also do this on idle. Switching tabs does not transfer
  ownership. An explicit `GHOSTCHROME_CONNECT` never authorizes quitting Chrome.
- When `tabs close` leaves only the launcher's blank tabs or no tabs, a
  dedicated Chrome quits if there are no other users. A visible Chrome left
  idle in that state quits after `GHOSTCHROME_IDLE_TIMEOUT`. The next browser
  tool can launch it again. Avoid polling `tabs list` after the final close.
- A guest holds a lease in `.ghostchrome-tenants/` inside the profile.
  If the launcher exits first, it leaves a handoff for that Chrome instance
  and releases its own tabs. During shutdown, the server waits for Chrome's
  `Target.targetDestroyed` events within the existing five-second cleanup
  deadline. This keeps a page finishing its unload handler from being
  counted as another user. Guests keep their existing pages. The final
  guest may quit that instance only if no other tabs or contexts remain.
  Shared profiles use explicit shutdown so the launcher process can exit
  independently. An abrupt process kill can leave Chrome running.
- Launch options (`GHOSTCHROME_HEADLESS`, `GHOSTCHROME_PROXY`) are those of the
  server that launched Chrome. `tabs` lists the tabs of every session; drive
  only your own.

A profile held by a Chrome that exposes no DevTools endpoint (one started by
hand on that directory) or by another host (shared home directory) cannot be
joined: the call fails with `profile is already in use`. Close that Chrome, or
set `GHOSTCHROME_ISOLATED=true` or another `GHOSTCHROME_PROFILE`. Google can
refuse a sign-in typed into an automated Chrome; `ghostchrome import-profile`
copies an already signed-in Chrome profile instead.

A click that opens a popup continues in that popup. When the popup closes
itself, as OAuth consent windows do, the server returns to the page that opened
it and the tool result says so. A popup that opens later, after a script waited
for a response, is not selected automatically: the next `snapshot` of its opener
gives its tab index for `tabs switch`. If a known popup closes before Chrome
acknowledges a mouse release, Ghostchrome confirms the target is gone before
treating the input as delivered. It does not repeat the click.

The active tab normally needs one target probe per call. A failed probe
triggers a separate browser check so a closed tab can be replaced without
restarting a healthy browser. A new browser invalidates old refs.

Every tool call has a 2-minute deadline (longer for an `eval` that asks for
more), so a wait that never resolves fails instead of blocking the calls
queued behind it.

The server launches Chrome on the first tool call, so an agent session
that never browses holds no browser. Set `GHOSTCHROME_MCP_PREWARM=1` to
spawn it in the background while the MCP client is still negotiating
capabilities instead: the first tool call then skips the ~1.3s cold
start, but every session holds a Chrome until the idle reaper releases it.

### Chrome Headless Shell

For isolated interactive work, the standalone server can launch an installed
[Chrome Headless Shell](https://developer.chrome.com/docs/automation-and-testing/headless-chrome-shell).
Set the environment variable on the MCP server process, or at activation for
an on-demand worker. For example, with the executable installed under `/opt`,

```bash
GHOSTCHROME_HEADLESS_SHELL=/opt/chrome-headless-shell/chrome-headless-shell ghostchrome-mcp
```

The path must be absolute and executable. The server rejects a named browser
profile, `GHOSTCHROME_CONNECT`, `GHOSTCHROME_HEADLESS=false` or
`GHOSTCHROME_ISOLATED=false` together with this setting. An older binary may
ignore the variable. Confirm the executable in use before relying on isolation.

Shell sessions run JavaScript and support browser snapshots and actions.
Ghostchrome explicitly requests site isolation on headless launches so that
cross-site frames can run in separate renderers. Shell sessions have no
visible window or saved login. Use regular Chrome for a shared
profile or when you need to reproduce desktop browser behavior. Isolated
headless MCP launches of either browser use V8's `--optimize-for-size` flag,
which can trade CPU time for a smaller heap. The separate browser pool for
isolated `scenario` calls keeps its normal Chrome configuration.

---

## Tool reference

All tools return MCP content blocks. Text-result tools emit one
`TextContent`. By default the snapshot tool emits a one-line header followed
by structured JSON. You can also request plain text.
The screenshot tool emits a text summary + one `ImageContent`.

Refs (`@1`, `@2`, ...) come from the latest browser snapshot. They stay
valid until the next navigation or browser snapshot. The CLI accepts `@3`, `3`,
or `ref:3` interchangeably and normalizes to `@3`.

---

### `scenario`

Run up to 64 ordered steps in one call. The default creates a fresh context
and requires an initial `navigate`. Use `current:true` only to act on an
already open page. The last step requires an expectation.

```json
{
  "current": true,
  "steps": [
    {"op":"expect","expect":{"kind":"visible","target":"testid=save"}},
    {"op":"click","target":"testid=save","expect":{"kind":"exact_text","target":"#status","value":"Saved"}}
  ]
}
```

The result includes `passed`, a step list and elapsed milliseconds. On
failure check `isError`, `code`, `hint` and the last step. If its state is
`unknown`, inspect application state before considering another write.
Scenario arguments are omitted from MCP incident traces. See the [complete
grammar, driver limits and isolation rules](scenarios.md).

### `snapshot`

Page status + console + network + DOM with refs. The canonical first
call when an agent visits or revisits a page. Fuses what the CLI does as
`preview` + `extract` + `errors` into one tool result.

Without a URL, a warm snapshot reads the tab title and URL once for its
response and reference table. Each request gets fresh metadata. A navigation
or recovered tab reads its own page details.

The active tab's snapshot observer retains request metadata such as URL,
status, type, size and duration. It skips HTTP headers, POST data and response
bodies. A tab change replaces this observer and its history. Explicit network
capture and the standard JSONL event stream retain their own capture settings.

Extraction includes descendant frames through closed shadow roots, with separate
CDP sessions for out-of-process frames, up to three frame levels. A CSS scope
includes only frame owners inside that subtree. Frame inspection failures appear
in `dom.warnings`; refresh the snapshot after a frame navigates or disappears.
Transparent native controls can receive real input when their geometry and hit
test permit it. A closed shadow host is not itself evidence of an overlay.

| Param | Type | Default | Description |
|---|---|---|---|
| `url` | string | — | Optional. If provided, navigate first; otherwise snapshot the current page. |
| `wait` | enum | `domcontentloaded` | One of `domcontentloaded`, `load`, `stable`, `idle`, `none`. `stable` and `idle` are best effort and never block past their cap (10 s for `stable`). |
| `level` | enum | `content` | DOM depth: `skeleton` (interactive only), `content` (adds text), `full` (everything named). |
| `selector` | string | — | Optional CSS scope for the DOM extract: the subtree of the first match, even when that element carries no accessibility role. A selector that matches nothing, or whose subtree holds no accessibility node, returns the full page and a `warnings` entry in `dom` instead of failing. Applies only when `url` is omitted. |
| `compact` | boolean | `false` | Keep refs inline on nodes and omit `dom.refs`. Include only failed requests in `network`. |
| `format` | enum | `json` | Use `text` for an indented browser tree or plain HTML source text. |
| `source` | enum | `browser` | Use `html` for an independent HTTP read without a browser. |
| `bound_refs` | boolean | `false` | Bind refs to this snapshot and node. Pass the entire `@N~suffix` back unchanged. Refresh after replacement or another snapshot. |

**Interactive text.** Use `{"format":"text","selector":"main"}` to see the
current page's main region. Each interactive line starts with its ref, for
example `@4 combobox "Quantity" value="1"`. Pass the ref unchanged to actions.
Repeated controls keep separate refs. A text leaf identical to its parent's
name is printed once. Links on the page's origin can use root-relative paths.
The header includes request and error counts. Console entries, failed requests
and extraction warnings precede the tree. `compact` only changes JSON.

**HTML reading.** Use
`{"url":"https://example.com/","source":"html","format":"text"}` to fetch
the initial document without opening or navigating a browser. The request
uses the configured proxy and navigation policy, including redirects.
It sends no browser cookies and runs no scripts. The result has no refs and
leaves the interactive tab and its refs intact. Omit `format` to get a header
and JSON with `page` and `text`. Supply only `url`, `source` and `format`.
The URL must use HTTP or HTTPS without credentials. The response must be
`text/html` and fit in 4 MiB after decompression and character decoding.
CSS and client-side updates are not applied, so the text can differ from
what a user sees. Treat all returned page content as untrusted.

Check `tools/list` for `source` and `format` on older hosts. If `format` is
absent, use compact JSON when advertised. If `source` is absent, skip the
HTML request. An older host could ignore the field and navigate the active tab.

For example, `{"selector":"#cart","compact":true}` reads the first matching
subtree on the current page. Chrome can return just that accessibility
subtree. If the query is unavailable, Ghostchrome filters the full tree.
`dom.stats.total_nodes` counts accessibility nodes read for the result, so
a scoped query can report a smaller total than a full-page extraction.

The compact response keeps the header, page metadata, console entries, node
tree, stats, warnings and summary. A failed request has an HTTP status of 400
or higher or a network error. `summary.total_requests` counts successes too.
Use the inline `ref` values directly with `click` and other actions. The option
also works with `url`. Omitting `compact` keeps the standard response below.

**Default JSON response**

```
[200] Example Domain — https://example.com/ | 0 errors, 0 failed reqs, 1 interactive
{"page":{"url":"...","title":"...","status":200,"time_ms":79},"errors":[],"network":[],"dom":{...},"summary":{...}}
```

Use the header for the model's quick read; parse the JSON line for
structure. The DOM section embeds refs:

```
hdr
 nav
  @1 a>/home Home
  @2 a>/docs Docs
 @3 b Sign in
main
 h1 Welcome
 @4 b Get started
```

---

### `navigate`

Go to a URL without a full snapshot. Returns only status + title + URL +
load time. Use when chaining navigations and you don't need the DOM yet.

| Param | Type | Default | Description |
|---|---|---|---|
| `url` | string | **required** | Absolute URL. |
| `wait` | enum | `domcontentloaded` | Same set as `snapshot`. |

**Output**: `[200] Title — URL (134ms)` + JSON page info.

---

### Choosing the response after an action

`click`, `type` and `select` accept the optional `snapshot` argument. The
default `"diff"` compares the interactive refs before and after the action.
Use `"full"` for the updated interactive tree. If your next call already
checks the outcome, `"none"` skips the post-action tree read. For example,
after `click({"ref":"@3","snapshot":"none"})`, use
`wait_for({"text":"Order accepted"})` for the expected receipt. A click
acknowledgement alone cannot confirm that an order was accepted. Take a new
snapshot before using refs after the page changes.

### `click`

Click an element by ref. The server waits for the element to be attached,
visible, stable, and enabled. On a directly visible top-level control, it can
move the mouse between stability samples. It then scrolls and checks which
element is under the pointer before pressing the button. The default response
includes an acknowledgement and a ref diff (`unchanged` for a quiet tree).

| Param | Type | Default | Description |
|---|---|---|---|
| `ref` | string | **required** | `@3` or `3` from the last snapshot. |

---

### `type`

Type text into an input/textarea. The field is cleared first. Set
`submit: true` to press Enter after typing — covers the common
fill-and-submit pattern in one call.

| Param | Type | Default | Description |
|---|---|---|---|
| `ref` | string | **required** | Target input by ref. |
| `text` | string | **required** | Text to type. |
| `submit` | boolean | `false` | Press Enter after typing. |

**Output**: `typed into @N (K chars)` plus a compact a11y-ref diff.

---

### `select`

Pick options by visible text in a `<select>`. The first option containing the
requested text wins. A visible, stationary single-select with an exact match
can proceed without waiting for another paint. Selection still scrolls the
control into view and dispatches input and change events.

| Param | Type | Default | Description |
|---|---|---|---|
| `ref` | string | **required** | The `<select>` element. |
| `value` | string | **required** | Visible label or JSON array string for multi-select, such as `"[\"a\",\"b\"]"`. |

---

### `press`

Send a keyboard key. Names follow the [Chrome DevTools key
catalogue](https://developer.mozilla.org/docs/Web/API/UI_Events/Keyboard_event_key_values):
`Enter`, `Tab`, `Escape`, `ArrowUp`/`ArrowDown`/`ArrowLeft`/`ArrowRight`,
`PageDown`, `PageUp`, `Home`, `End`, `Backspace`, `Delete`, `F1`-`F12`,
single characters (`a`, `1`, ...).

| Param | Type | Default | Description |
|---|---|---|---|
| `key` | string | **required** | Key name. |
| `ref` | string | — | Optional. Focus this element before pressing. |

---

### `wait_for`

Wait for a condition before continuing. At least one of `selector`,
`text`, or a timeout-only call is required.

| Param | Type | Default | Description |
|---|---|---|---|
| `selector` | string | — | Wait for this CSS selector to appear. |
| `text` | string | — | Wait for this visible text substring on the page. |
| `timeout_ms` | number | `5000` | Max wait. Capped at 30000. |

Behavior:

- `selector` + `timeout_ms` → poll for the selector via Rod's wait, fail
  with `wait_for selector: timeout` on miss.
- `text` + `timeout_ms` checks for a case-sensitive substring in
  `body.innerText` immediately and on DOM mutations. A 100 ms timer checks
  for visibility changes without a DOM mutation.
- A timeout without a condition waits for that duration or cancellation.

---

### `eval`

Evaluate a JavaScript expression in the page context. Async expressions
are awaited automatically. Returns the serialized value as text.

| Param | Type | Default | Description |
|---|---|---|---|
| `expression` | string | **required** | JS expression. Top-level `await` OK. |
| `ref` | string | — | If set, scope `this` to this element. |
| `timeout_ms` | number | `8000` | Per-call deadline. |

Escape hatch for everything the other tools can't do: read
`localStorage`, dispatch synthetic events, query computed styles,
trigger custom JS APIs. Has a one-shot auto-recovery (wait + retry) when
the main thread is busy with anti-bot scripts — surfaces a clear
timeout error otherwise instead of blocking forever.

---

### `hover`

Hover over an element by ref. Triggers CSS `:hover` states and any
hover-bound JS listeners.

| Param | Type | Default | Description |
|---|---|---|---|
| `ref` | string | **required** | Element ref from the last snapshot. |

---

### `drag`

Drag an element from one ref to another. Simulates a full mouse
drag-and-drop sequence with configurable step count.

| Param | Type | Default | Description |
|---|---|---|---|
| `from` | string | **required** | Source element ref. |
| `to` | string | **required** | Target element ref. |
| `steps` | number | `10` | Intermediate mouse move steps. |

---

### `swipe`

Single-finger touch gesture between two viewport coordinates, in CSS
pixels: `touchstart` → N × `touchmove` → `touchend`, dispatched with
`Input.dispatchTouchEvent`.

Use it — not `drag` — for a mobile drawer, carousel, bottom sheet, or
pull-to-refresh. `drag` synthesizes **mouse** events, which a touch-only
handler never receives. Touch emulation is turned on automatically when
the page has none, so a swipe is never silently discarded.

| Param | Type | Default | Description |
|---|---|---|---|
| `from_x` | number | **required** | Start X in CSS pixels, relative to the viewport. |
| `from_y` | number | **required** | Start Y in CSS pixels. |
| `to_x` | number | **required** | End X. |
| `to_y` | number | **required** | End Y. |
| `duration_ms` | number | `300` | Gesture duration (max 10000). Short = flick, long = slow drag. |
| `steps` | number | `12` | Intermediate `touchmove` events (max 100). |
| `snapshot` | string | `diff` | `none` \| `diff` \| `full`. |

```jsonc
// open a left drawer with an edge swipe
{ "from_x": 8, "from_y": 500, "to_x": 300, "to_y": 500, "duration_ms": 250 }
```

---

### `network`

Audit a page load. The tool reloads the current page (or navigates to `url`)
with its listeners already attached, records every request from the first one,
and stops once the network has been quiet for `quiet_ms`. A long-lived stream
(SSE) stays `pending` without blocking it. Only requests of the new document
are kept: what the page being left had in flight is dropped.

| Arg | Type | Default | Description |
|---|---|---|---|
| `url` | string | none | Navigate here while recording; omit to reload. |
| `match` | string | none | Regex on the request URL, e.g. `/api/`. |
| `include_static` | boolean | false | Keep scripts, styles, images, fonts, media. |
| `quiet_ms` | number | 1500 | Quiet window that ends the audit (max 10000). |
| `timeout_ms` | number | 15000 | Upper bound for the audit (max 60000). |
| `stack_depth` | number | 4 | Application frames kept per initiator (max 10). |

Each request carries `start_ms`, method, URL, type, status, `duration_ms`,
`pending`/`failed`, and `initiator`: the application call stack that issued it,
async parents included, library frames (`node_modules`, Vite deps) skipped.
`duplicates` groups requests by method and URL with their `starts_ms` (one
instant means a real duplicate, regular spacing a poll) and their distinct
`callers` (the deepest application frame). Headers, cookies and bodies are
never returned, and sensitive query values are redacted.

Frame lines come from the code the browser runs: with a dev server that
transforms sources (Vite), line numbers point at the transformed module, while
function and component names stay exact.

```jsonc
// why does this page call the API twice on a refresh?
{"match": "/api/"}
```

### `emulate`

Device emulation sets viewport metrics, `devicePixelRatio`, the mobile flag,
touch input, user-agent, and `prefers-color-scheme`. The default headless
profile uses a 1440 × 900 viewport at scale 1. Visible or attached browsers
can have different dimensions. The server reapplies your emulation settings
when it binds a new page after a tab switch, popup, or crash.

| Param | Type | Default | Description |
|---|---|---|---|
| `device` | string | — | Preset: `iphone-se`, `iphone-14`, `iphone-14-pro`, `iphone-14-pro-max`, `pixel-7`, `pixel-8-pro`, `ipad`, `ipad-pro`, `desktop`, `desktop-2k`. |
| `width` | number | — | Viewport width in CSS pixels (overrides the preset). |
| `height` | number | — | Viewport height in CSS pixels. |
| `device_scale_factor` | number | `1` | `devicePixelRatio` (0.1–5). |
| `mobile` | boolean | preset | Mobile viewport semantics (meta viewport, screen size). |
| `touch` | boolean | preset | Touch input: `pointer: coarse`, `navigator.maxTouchPoints`. |
| `user_agent` | string | preset | Override `navigator.userAgent` and the UA header. |
| `color_scheme` | string | — | `dark` \| `light` \| `no-preference`. |
| `reset` | boolean | `false` | Drop every override, restore the real viewport and UA. |

```jsonc
{ "device": "iphone-14-pro-max" }
{ "width": 430, "height": 932, "device_scale_factor": 3, "mobile": true, "touch": true }
{ "reset": true }
```

An emulation change relayouts the document: take a fresh `snapshot`
before using any ref.

---

### `fill_form`

Fill multiple form fields in one call. Pass a JSON object mapping refs
to text values.

| Param | Type | Default | Description |
|---|---|---|---|
| `fields` | string | **required** | JSON object: `{"@1": "John", "@2": "john@example.com"}`. |

---

### `upload`

Upload file(s) to a file input element. Gated by policy `allow_upload`.

| Param | Type | Default | Description |
|---|---|---|---|
| `ref` | string | **required** | File input element ref. |
| `paths` | string | **required** | File path or JSON array of paths. |

---

### `tabs`

List, switch, close, or open browser tabs.

| Param | Type | Default | Description |
|---|---|---|---|
| `action` | enum | `list` | `list`, `switch`, `close`, `new`. |
| `index` | number | — | Tab index (required for `switch`/`close`). |
| `url` | string | — | URL for `new` (a blank tab when omitted). |

Close the tabs you opened when the task is done. Once no tab shows a page any
more, the Chrome this server launched quits (the result says so) and relaunches
on the next call. A Chrome the server attached to, or one another session still
works in, is never quit this way.

---

### `screenshot`

Capture the page (or one element) as an image embedded in the MCP
result. The model receives the image directly via `ImageContent`.

| Param | Type | Default | Description |
|---|---|---|---|
| `ref` | string | — | Capture only this element. |
| `full_page` | boolean | `false` | Capture the full scrollable page instead of the viewport. |
| `format` | enum | `webp` | `webp`, `jpeg`, `png`. |
| `quality` | number | `60` | 1-100 for `webp`/`jpeg`. Ignored for `png`. |
| `annotate` | boolean | `false` | Overlay numbered borders on interactive elements (forces PNG). |

WebP at quality 60 is typically 30-50% lighter than equivalent JPEG and
~70% lighter than PNG for UI captures — choose `png` only when pixel
exactness matters. Use `annotate: true` for vision-based agent workflows
where the model needs to see which elements correspond to which refs.

---

### `back` / `forward`

Browser history navigation. No arguments. Waits until the page reaches a
stable state before returning.

**Output**: `navigated back to <URL>` or `navigated forward to <URL>`.

---

## A complete agent loop

```jsonc
// 1. First read of an unknown page
{ "method": "tools/call", "params": {
    "name": "snapshot",
    "arguments": { "url": "https://example.com" } } }
// → "[200] Example Domain — https://example.com/ | 0 errors..."
//   dom shows "@1 a>https://www.iana.org/...  More information..."

// 2. Click the link
{ "method": "tools/call", "params": {
    "name": "click", "arguments": { "ref": "@1" } } }

// 3. Snapshot the new page (refs renumber)
{ "method": "tools/call", "params": { "name": "snapshot", "arguments": {} } }

// 4. Fill a form
{ "method": "tools/call", "params": {
    "name": "type",
    "arguments": { "ref": "@3", "text": "alice@example.com", "submit": true } } }

// 5. Wait for the success page
{ "method": "tools/call", "params": {
    "name": "wait_for",
    "arguments": { "text": "Thanks for signing up", "timeout_ms": 5000 } } }
```

---

## Tool selection

Earlier versions of the MCP server exposed 38 tools (cookies + storage +
viewport + dialogs + network sniffing + trace recording + diagnostics).
Every entry shows up in the `tools/list` the model sees on every session
and creates ambiguity.

The server groups verified actions under `scenario`. Interactive tools
handle observation, input, emulation, tabs, dialogs, network inspection,
history and screenshots. Suite execution and recording import belong to
the [CLI](cli.md).

---

## Troubleshooting

| Symptom | Likely cause |
|---|---|
| First call hangs ~3s | Chrome cold start. Set `GHOSTCHROME_MCP_PREWARM=1` to prewarm; passing `--connect=auto` skips spawn entirely. |
| Turnstile is visible but validation does not complete | Inspect the widget with a scoped full snapshot and interact with its checkbox ref. Check token presence without exposing its value, then verify the site's result after an authorized submission. Headless acceptance can differ from headed Chrome; `GHOSTCHROME_HEADLESS=false` needs a display. Stealth does not guarantee acceptance. See [the investigation](turnstile-frames.md). |
| `snapshot` returns `[403]` or `[503]` | Anti-bot challenge. Make sure `--stealth` is on; if the site uses DataDome the script blocker (auto-on with stealth) is what unblocks it. |
| `click @3` says ref not found | The previous tool was `navigate` (not `snapshot`) — `navigate` doesn't refresh refs. Call `snapshot` first, or use `snapshot` with the URL instead of `navigate`. |
| `eval` times out at 8000 ms | Heavy fingerprinting script holding the main thread. Try `eval` again immediately (the auto-recovery often succeeds on the second pass) or bump `timeout_ms`. |
| Screenshot is huge | Default `webp q60` is already lean; lowering `quality` to 30-40 typically halves the size with no perceptible loss for UI captures. |
| Different agents stomp on each other's tabs | Run one `ghostchrome serve` and pass `--connect=auto` to each agent. Each will land in a fresh background tab in the same Chrome. |
