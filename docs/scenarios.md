# Verified browser scenarios

Use `scenario` for a sequence whose outcome the caller can describe. Use
`snapshot` to discover an unfamiliar page first. A scenario runs each action
once, waits for read-only conditions, and stops at its first failed step.
The last step always needs an expectation.

## Run a first check

This example uses a synthetic shop. Set the URLs and selectors to a fixture
you control. Keep the order ID unique for each independent run. The server
must expose a read-only ledger for that ID.

```json
{
  "name": "order once",
  "steps": [
    {"op":"navigate","url":"{{shop}}","expect":{"kind":"title","value":"Clean"}},
    {"op":"click","target":"testid=pay","expect":{"kind":"response","method":"POST","path":"/save","status":201}},
    {"op":"expect","expect":{"kind":"exact_text","target":"#status","value":"{{confirmation}}"}},
    {"op":"expect","expect":{"kind":"requests","method":"POST","path":"/save","value":"1"}},
    {"op":"navigate","url":"{{ledger}}","expect":{"kind":"exact_text","target":"output","value":"1"}}
  ]
}
```

Save the case as `order.json`. Supply a fixture-specific `data.json` like this.

```json
{
  "shop":"http://127.0.0.1:8080/order-demo",
  "confirmation":"Saved order-demo",
  "ledger":"http://127.0.0.1:8080/ledger/order-demo"
}
```

```bash
ghostchrome test order.json --data data.json --json --junit result.xml
```

A response proves what the browser observed. The confirmation checks what
the customer saw. The ledger independently checks how many orders were saved.
The [loopback harness](../tools/benchmark/scenario_clients.py) creates its
own server and runs this case through the CLI, JSONL, MCP and both SDKs.

## Choose a surface

| Surface | Input | Failure |
|---|---|---|
| CLI `test` | One case or an array, from a file or `-` | Nonzero exit for invalid input, a failed case or a report write error |
| MCP `scenario` | `steps`, optional `current` and `timeout_ms` | `isError` with a JSON report for executed failures |
| JSONL `agent` | `{"op":"scenario","args":{...}}` | `ok:false` with `error_code:"scenario_failed"` and a report in `result` for executed failures |
| [TypeScript](../sdk/examples/typescript/scenario.ts) | `await gc.scenario({steps})` | Inspect `GhostchromeError.response.result` |
| [Python](../sdk/examples/python/scenario.py) | `report, _ = gc.scenario(steps)` | Inspect `ScenarioError.report` |

Invalid requests may fail before a report exists. MCP and SDK clients pass
actual string values. Whole-field `{{name}}` substitution belongs to the CLI.
Always close SDK clients, including on exceptions.

### Isolation

An isolated scenario starts with `navigate` to an absolute HTTP or HTTPS URL
without embedded credentials. Chromium uses a dedicated headless process
and a fresh context per case. Separate contexts keep their own cookies, local
storage, tabs and popups. Use one case per account. Contexts still share the
same underlying application, so give each writer distinct server-side test data.

Stdio MCP runs up to four isolated cases concurrently. The
[on-demand worker](mcp.md#on-demand-mcp) shares five slots across clients
and starts a second browser for five more only when the first is full.
The JSONL stream is ordered.
The pool is created on demand and closed with its owner. MCP also releases
the browser after its configured idle period. A context is disposed on
success, failure or cancellation. A cleanup error invalidates a pass.

`current:true` is an explicit opt-in on MCP or JSONL for an already open
interactive page. This use shares the page's actual state, invalidates its
old refs and leaves the page open. It cannot switch windows. A missing page
is an error. CLI suites reject `current`, connection, profile and session flags.

## Steps and checks

Each case has 1 to 64 ordered steps. Use an optional `name` for a CLI report.
Use simple non-sensitive names. A case defaults to 30 seconds, with a maximum
of 120 seconds. Each step defaults to 5 seconds, with a maximum of 30 seconds.
Use `timeout_ms` at the appropriate level. A zero value selects the default.
Browser startup and teardown can finish after a deadline so created resources
can be identified and released.

| Operation | Fields and behavior |
|---|---|
| `navigate` | `url`, returns to the top frame of the selected window |
| `click`, `hover` | `target` must identify a single element |
| `fill` | `target` and string `value`, including the empty string to clear a field |
| `select` | `target` and the exact option `value` |
| `upload` | `target` and one absolute file path in `value` on the browser host |
| `press` | `value` is Enter, Tab, Escape, Space or an arrow key on the focused element |
| `frame`, `top` | Scope to the selected frame by `target` or return to its top document |
| `popup`, `opener` | Enter one unambiguous child window or return to its opener |
| `expect` | A read-only step with a nested `expect` object |

Pass an explicit string for `fill`, `select` and the `value` check.
Omitting `value` or passing `null` is an error. Use `"value":""` to clear
a text field or check for an empty value.

Use CSS, `testid=save`, `getByLabel("Note")`, `getByText("Remove")`,
`getByRole("button", { name: "Order" })` or `shadow=#host >> button`.
Use `frame` before targeting a subdocument. The shadow form accepts a CSS
host and one child selector. Locators are resolved on each step. An ambiguous
action fails before dispatch. Ephemeral `@N` and `eN` refs are rejected.
For interactive exploration, request `bound_refs:true` on MCP `snapshot` or
JSONL `extract` and return each ref verbatim. Refresh after navigation,
a replacement or a new snapshot. Plain ordinals still refer to the latest
snapshot only.

Attach `expect` directly to an action or to a separate `expect` step.
Use `kind` and the following fields.

| Kind | Condition |
|---|---|
| `text`, `exact_text` | Visible text contains or equals `value`, scoped to optional `target` |
| `title`, `url` | Exact `value`. For a URL beginning with `/` compare the pathname only |
| `value` | Current `target` value equals the expected string |
| `visible`, `hidden`, `enabled`, `checked` | State of `target`. An absent target also satisfies `hidden` |
| `count` | Number of matching elements equals the nonnegative integer string in `value` |
| `response` | Uppercase `method`, exact escaped `path` without query or fragment, integer `status` |
| `requests` | Same `method` and `path` with a nonnegative integer string in `value` |
| `no_console_errors` | No captured error since observation started, up to the check |

Observation starts before dispatch. Use a response check on the action
that should issue the request. A standalone network check can see matching
requests from earlier steps in this case. Matching uses the origin of the
last explicit navigation or the initial interactive document. Network checks
cover the observed window. Counts and negative assertions describe the
observation so far. After a delayed operation, wait for a positive completion
signal before checking a count or absence. An error response cannot be hidden
by a later success. Use an independent application check for durable effects.

## Reuse a recording

Record only synthetic data. A raw recording can include page text, paths,
selectors and ordinary input. Common sensitive fields are masked, and URL
query strings and fragments are stripped. Keep raw recordings private.

```bash
ghostchrome record http://127.0.0.1:8080/order-demo --output recording.jsonl
ghostchrome test import recording.jsonl --expect-text '{{confirmation}}' > recorded.json
ghostchrome test recorded.json --data replay-data.json --json
```

Stop recording with Ctrl-C. The importer replaces navigation URLs, input
values and nonstructural targets with parameters such as `url_1`, `input_1`
and `target_1`. Supply them as string properties in `replay-data.json`.
It keeps simple IDs and names. Later recorded navigations become URL
assertions so a click is never followed by a duplicate navigation. Unsupported
events, including recorded scrolls, stop import. Check the template and add
business-level assertions before putting it into CI.

## Run a suite

```bash
ghostchrome test suite.json --workers 4 --shard 1/2 --json \
  --junit run-1.xml --failure-layout run-1.svg
```

The input limit is 8 MiB per suite, 256 KiB per case and 10,000 selected
runs. Validate the entire input before dispatch. Shards assign cases by
input position, starting at one. `--workers` accepts 1 through 8 for Chromium.
Output order follows the input. `--repeat N` runs the selected cases N times
in fresh contexts and retains each verdict. It also repeats writes. No
failure triggers an automatic retry. Use a new report path on each run.

Reports contain `passed`, `steps` and `duration_ms`. On failure inspect
`code`, `hint` when available and the last step. Read its `state` before
deciding whether to take another action.

| State | Meaning |
|---|---|
| `not_sent` | A target or precondition failed before dispatch |
| `sent` | The driver dispatched an action with no attached expectation |
| `verified` | The expectation matched |
| `failed` | A read-only check failed or a contradiction was observed |
| `unknown` | The action may have taken effect. Inspect persisted state before any new action |

Evidence is bounded to eight event summaries and eight DOM elements when
available. Checks involving strings report status or length. Raw console
text, headers, request bodies and form values are excluded. `--failure-layout`
draws up to eight masked viewport diagrams from typed geometry. Orange boxes
mark up to four candidates for the failed action or check, resolved again at
diagnostic time. This artifact contains no browser pixels or DOM
text. An unavailable document or expired case can leave geometry empty.
The report and JUnit are diagnostics. Only a scenario describes how to run
the test again.

## Driver support

| Engine | Connection | Scope |
|---|---|---|
| Chromium | Direct CDP, on demand | All surfaces, isolated contexts, network and console checks |
| Firefox | `--engine firefox --webdriver http://127.0.0.1:4444` | CLI suite, one worker per endpoint, events via WebDriver BiDi |
| WebKitGTK MiniBrowser | `--engine webkit --webdriver http://127.0.0.1:4445` | CLI suite, one worker per endpoint, events require successful BiDi negotiation |

Supply a dedicated local driver service for the optional engines. Each
case creates and deletes its own session. Ghostchrome leaves the service
running. The endpoint must be a loopback HTTP root with an explicit port.
Missing event capabilities fail with `unsupported` before executing the case.
The [BiDi specification](https://w3c.github.io/webdriver-bidi/#websocket-url)
defines the `webSocketUrl` capability used to negotiate the event connection.
There is no silent fallback to Chromium. WebKitGTK coverage does not certify
Safari or a Playwright browser build.

### Migrating a Playwright suite

Choose a controlled journey and translate its locators and expectations.
Use an independent test namespace for each runner. Compare the same
assertions, injected faults, exit codes, wall time and peak resident memory
with the same number of workers and no retries. Track omitted cases and
capability errors separately. Keep the existing check until both runners
give the expected verdict for the required browser and fixture. The API does
not execute arbitrary Playwright source, hooks or plugins. See the [benchmark
protocol](../tools/benchmark/README.md#verified-scenarios).
