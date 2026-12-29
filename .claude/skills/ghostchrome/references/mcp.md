# MCP reference

Read this reference only after the installation manifest selects `mcp`. Use the
registered Ghostchrome MCP connection. Do not invoke the CLI or spawn a second
MCP process from a shell. The host can use stdio or the authenticated local
on-demand endpoint. Both expose the same tools.

An on-demand upgrade preserves the endpoint but replaces the browser.
Reopen the page and take a fresh snapshot after a worker restart. Check
the outcome of an interrupted write before attempting it again.

## Tool flow

Start with `snapshot` when entering or revisiting a page. It returns page
metadata, console/network observations, and a compact accessibility tree with
refs. Use a fresh snapshot after navigation, a route transition, a modal, or a
DOM-changing interaction.

When the server advertises `format`, prefer `{"format":"text"}` on `snapshot`
for interactive reading. Pass each inline ref unchanged to actions.
Keep the default ref diff unless the next call already checks the result.
In that case, if advertised, `"snapshot":"none"` on `click`, `type` or
`select` skips the extra tree read. Verify the effect before the next action.

For a separate public HTML read without scripts, cookies, refs or tab
changes, use `{"url":"https://example.com/","source":"html","format":"text"}`
only if both fields are advertised. Never send `source` to an older host
that might ignore it and navigate the active tab.

For structured data on hosts advertising `compact`, pass
`{"compact":true}` to `snapshot`. Read refs inline in
`dom.nodes`. Use the default response for the full network list or `dom.refs`.
On the current page, add `selector` to limit extraction to one subtree.

The server exposes 21 tools.

```text
snapshot, navigate, click, type, select, press, hover, drag, swipe, emulate,
fill_form, upload, tabs, dialog, wait_for, eval, screenshot, back, forward,
network, scenario
```

Use `scenario` for a known sequence. Default isolation creates a fresh
context for each call. Begin with `navigate` and end with `expect` on an
action or a separate check. Use `current:true` only for the already open
page. A request can contain up to 64 steps. Never replay a write whose
state is `unknown`. The following example only reads the current page.

```json
{"current":true,"steps":[{"op":"expect","expect":{"kind":"visible","target":"testid=save"}}]}
```

For exploration, `snapshot` accepts `bound_refs:true`. Return the entire
ref verbatim and take a fresh snapshot after a replacement or navigation.

Use `network` to audit a page load: it reloads (or navigates) with listeners
already attached and returns every request with the application call stack
that issued it, plus duplicates grouped with their start times and callers.
Prefer it to `eval` on the Resource Timing buffer, which a dev server fills
with modules before the first API call.

Use refs from the current snapshot for interaction. Validate each mutating tool
call through a URL/title change, a control state, visible text, or a new
snapshot. Use `wait_for` with a selector or state condition for dynamic pages;
prefer a bounded condition over arbitrary sleeps. Use `screenshot` for visual
evidence, not as a replacement for semantic extraction.

## Device emulation and touch gestures

The default headless profile uses a 1440 × 900 desktop viewport at scale 1.
Visible or attached browsers can differ. Check the actual dimensions before
comparing layouts. Use `emulate` to install a mobile or touch profile.

```jsonc
// iPhone 14 Pro Max, by preset
{"device": "iphone-14-pro-max"}
// the same geometry, stated explicitly
{"width": 430, "height": 932, "device_scale_factor": 3, "mobile": true, "touch": true,
 "user_agent": "Mozilla/5.0 (iPhone; CPU iPhone OS 17_3 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.3 Mobile/15E148 Safari/604.1"}
// iPhone 15 Pro Max as an installed (standalone) PWA: Dynamic Island + home indicator
{"device": "iphone-14-pro-max", "safe_area_top": 59, "safe_area_bottom": 34}
// back to an un-emulated desktop tab
{"reset": true}
```

Presets are `iphone-se`, `iphone-14`, `iphone-14-pro`, `iphone-14-pro-max`,
`pixel-7`, `pixel-8-pro`, `ipad`, `ipad-pro`, `desktop`, and `desktop-2k`.
Individual axes override the preset, and `color_scheme` emulates
`prefers-color-scheme`. `safe_area_top`, `safe_area_right`, `safe_area_bottom`
and `safe_area_left` set what `env(safe-area-inset-*)` resolves to, in CSS
pixels; an absent axis keeps its value and an explicit 0 clears it. The reply
says `via cdp` when the browser honours `Emulation.setSafeAreaInsetsOverride`
and `via css-rewrite` on an older Chromium, where every same-origin style rule
that references the insets is copied with the values substituted (a
cross-origin stylesheet stays untouched). A landscape phone swaps the values:
top and bottom become the sides. The profile survives a tab switch, a popup, and a
browser relaunch, because the server replays it whenever it binds a new page.
An emulation change relayouts the document: take a fresh snapshot before using
any ref, and reset when the mobile part of the flow is finished.

`swipe` dispatches `touchstart`, a series of `touchmove` events and `touchend`
between two viewport coordinates in CSS pixels. Use it for a drawer, a
carousel, a bottom sheet, or pull-to-refresh.
`drag` sends mouse events only, which a touch-only handler never receives.

```jsonc
// open a left drawer: swipe right from the screen edge
{"from_x": 8, "from_y": 500, "to_x": 300, "to_y": 500, "duration_ms": 250}
// scroll a list with a flick
{"from_x": 215, "from_y": 700, "to_x": 215, "to_y": 200, "duration_ms": 150, "steps": 20}
```

A short duration reads as a flick and can trigger momentum; a longer one reads
as a deliberate drag. Touch emulation is enabled automatically when a swipe is
requested on a page that has none, so the gesture is never silently discarded.

There are no recipes, CLI session commands, `perf`, `capture`, or JSONL batch
operations on this MCP surface. Request an explicit CLI-mode setup switch when
one of those capabilities is required; never call an unregistered checkout as a
fallback.

## On-demand connections

Use the existing host connection. Do not read the token or print headers.
The OS starts one worker for authenticated local sessions. Keep a distinct
MCP session for each workflow. Interactive state belongs to that session.
Discovery expires after 30 seconds. After a tool finishes, idle sessions
expire after five minutes by default. In-flight calls and visible pages
prevent automatic collection. After a cold wake, navigate again if needed
and take a new snapshot. Never reuse stale refs or replay an uncertain write.

For diagnostics, the operator can use `ghostchrome-mcp ps` and
`ghostchrome-mcp gc` without waking the browser. Do not terminate an active
worker or edit client registrations as a recovery step.

## Stdio configuration shape

The setup command writes the equivalent of this configuration for MCP-capable
clients. Replace the placeholder with the absolute path emitted by
`ghostchrome setup status`; never point at a repository build.

```toml
[mcp_servers.ghostchrome]
command = "/home/user/.ghostchrome/bin/ghostchrome-mcp"
args = []
```

Setup leaves stealth off: a visible Chrome keeps its real identity, which
sign-ins need. Add `--stealth` by hand only for a flow that requires it.

Claude Code and other clients may store the same command in a JSON or their own
configuration format. Let setup render those formats and preserve unmanaged
fields. A mode switch removes only the Ghostchrome entry that setup owns.

## Stdio runtime controls

Configure the standalone server through environment variables when setup or the
client supports them:

| Variable | Purpose |
| --- | --- |
| `GHOSTCHROME_CONNECT` | Attach to a local or explicit CDP endpoint instead of spawning Chrome. |
| `GHOSTCHROME_HEADLESS` | `true` hides Chrome. Default: visible where a display exists (macOS, Windows, Linux with `DISPLAY`). |
| `GHOSTCHROME_STEALTH` | Enable anti-fingerprint patches when policy permits. |
| `GHOSTCHROME_PROFILE` | Persistent profile name, default `mcp`: logins survive restarts. Servers on the same profile share one Chrome, each in a tab of its own. |
| `GHOSTCHROME_ISOLATED` | `true` for a throwaway profile instead of the persistent one. |
| `GHOSTCHROME_HEADLESS_SHELL` | Absolute path to an installed Chrome Headless Shell for isolated, headless interactive sessions. Incompatible with a named profile or an attached browser. Older servers may ignore it. |
| `GHOSTCHROME_TIMEOUT` | Bound individual tool operations. |
| `GHOSTCHROME_MCP_PREWARM` | Launch the browser at startup instead of on the first tool call. |
| `GHOSTCHROME_IDLE_TIMEOUT` | Release idle Chrome while retaining the stdio server. |
| `GHOSTCHROME_PAGE_IDLE_TIMEOUT` | Earlier cleanup of owned pages or the server's tabs in an attached Chrome. |

After 5 minutes without a tool call a headless server can blank its pages
or release its browser. A server attached to an external Chrome closes its
own tabs. Take a new snapshot when resuming.
The default idle timeout is 5 minutes. The MCP process remains available while
the browser is released; the next browser tool call recreates the context. This
keeps idle RSS bounded without requiring a client re-registration.

A visible Chrome keeps its pages on idle. On success, error or cancellation,
close only the tabs created for the task with `tabs` `close`. Check the target
IDs before using tab indexes. A dedicated Chrome with no other users can quit
after the last page closes or after the idle timeout. Avoid `tabs list` after
the final close because a new call can launch Chrome again. Never kill Chrome
processes to close the window.

Several agent sessions can run at once on the same profile. The first server
launches Chrome. Each later one joins it and works in a window of its own with
the same logins. `tabs` lists the tabs of every session. Drive only your own.
If the launcher exits first, guests keep their live pages. The last guest
can release the dedicated Chrome once no other user remains.

## Lifecycle and protocol hygiene

For stdio, keep JSON-RPC traffic on stdin/stdout. Treat stderr as diagnostics and
never parse it as tool output. Allow the client to close stdin when the flow is
complete. On graceful shutdown, the server releases its tabs and disconnects
its CDP client. If a server appears stuck, inspect `ghostchrome setup doctor
--strict` and the client process tree before stopping it; do not kill unrelated
Chrome instances.

Each MCP client should hold one Ghostchrome connection. Duplicate registrations
can create one browser per server and inflate memory. Remove stale managed
entries through `ghostchrome setup switch --to mcp --yes`, not by deleting
arbitrary client configuration sections.

## MCP failures

For a missing tool connection, report the client and mode mismatch and run the
setup doctor. For a tool timeout, retain the last snapshot, check `errors`, and
retry only an idempotent operation once when the page is still reachable. Avoid
repeating form submissions, uploads, purchases, or destructive actions without
fresh confirmation. For a browser launch failure, report the missing executable
or native dependency and stop; do not silently switch transports.
