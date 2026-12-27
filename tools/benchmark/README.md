# Benchmark Harness

This folder contains a reproducible benchmark harness to compare browser stacks for LLM agents:

- `ghostchrome`
- `Playwright`

and agent CLIs:

- `Codex`
- `Claude Code`

The benchmark is task-based. It is designed to answer the only comparison that matters:

`tokens per successful task`

instead of only `tokens per snapshot`.

Connection-mode latency (daemon, attach, MCP, Docker, GitHub launcher) has its
own runner, `cdp_modes.py`, and results in
[`results-cdp-modes.md`](results-cdp-modes.md). The CI `docker` job reruns it
and writes the table to the job summary.

## Verified scenarios

Run these commands from the repository root with Chrome available. The
fixtures use a random loopback port and temporary homes. The SDK comparison
also uses Bun. The runners refuse to overwrite a details file.

```bash
go build -ldflags '-s -w' -o .local/bin/ghostchrome ./cmd/ghostchrome
go build -ldflags '-s -w' -o .local/bin/ghostchrome-mcp ./cmd/ghostchrome-mcp
python3 tools/benchmark/scenario_clients.py --binary .local/bin/ghostchrome --mcp .local/bin/ghostchrome-mcp
python3 tools/benchmark/scenarios.py --binary .local/bin/ghostchrome --set core --count 20
python3 tools/benchmark/scenarios.py --binary .local/bin/ghostchrome --set holdout --count 10
python3 tools/benchmark/scenarios.py --binary .local/bin/ghostchrome --set faults --count 7
python3 tools/benchmark/scenarios.py --binary .local/bin/ghostchrome --set accounts --count 250 --workers 1 2 4 8
python3 tools/benchmark/scenarios.py --binary .local/bin/ghostchrome --count 10000 --workers 4 --details .local/stress.jsonl
python3 tools/benchmark/scenario_mcp.py --binary .local/bin/ghostchrome-mcp --rounds 6 --count 30
```

The CLI harness checks server-side order IDs, cookie separation, ordered
results and JUnit. The fault group expects every defect to fail at its
designated step with evidence. The MCP run alternates idle and waiting
peers, cancels after a confirmed write, verifies an interactive witness,
then disconnects during another write. Compare aggregate throughput,
per-case verdicts and the 95th percentile of independent calls.

For cold starts, supply two local executables and use the same Chrome
installation. Each measurement starts a new server and a fresh profile.

```bash
python3 tools/benchmark/cold_start.py --before "$BASELINE_MCP" --after .local/bin/ghostchrome-mcp \
  --rounds 30 --details .local/cold.jsonl
```

### Optional comparison environment

Install reference packages only in a dedicated scratch directory. The
product and its ordinary checks have no dependency on these packages.
Set `CHROME_BIN` to the absolute path of the Chrome executable.

```bash
ref="$(mktemp -d)"
(cd "$ref" && printf '%s\n' '{"private":true}' > package.json && \
  bun add --ignore-scripts --exact @playwright/test@1.66.1 @playwright/mcp@0.0.88 gpt-tokenizer@4.1.2)
python3 tools/benchmark/scenario_reference.py --binary .local/bin/ghostchrome \
  --mcp .local/bin/ghostchrome-mcp --modules "$ref/node_modules" --chrome "$CHROME_BIN" \
  --mode mcp --tokenizer "$ref" --rounds 10 --details .local/mcp-pairs.jsonl > .local/mcp-pairs.log
python3 tools/benchmark/scenario_reference.py --binary .local/bin/ghostchrome \
  --mcp .local/bin/ghostchrome-mcp --modules "$ref/node_modules" --chrome "$CHROME_BIN" \
  --mode test --rounds 30 --defects --details .local/test-pairs.jsonl > .local/test-pairs.log
python3 tools/benchmark/scenario_summary.py --mode mcp --rounds 10 \
  --details .local/mcp-pairs.jsonl --log .local/mcp-pairs.log
python3 tools/benchmark/scenario_summary.py --mode test --rounds 30 \
  --details .local/test-pairs.jsonl --log .local/test-pairs.log
```

MCP pairs run one deterministic call per side against the same fixture.
The reference uses the code tool with generated fixture code. Never run
untrusted input through it. The optional tokenizer counts canonical tool
arguments, results and catalogs separately with `o200k_base`. This measures
protocol cost. Agent comparisons also need identical models, instructions,
budgets and complete transcripts. Test pairs use one worker, zero retries
and equivalent assertions. The sampled process-tree RSS can count shared
pages multiple times. It excludes processes outside the runner's ancestry.
The summary checks that every pair is present and resamples entire paired
rounds 5,000 times. Its intervals describe variation on this fixed corpus.
The tokens per success include failed attempts in the numerator.

Use `--engine firefox --webdriver http://127.0.0.1:4444` on `scenarios.py`
for an independent, dedicated Firefox service. For WebKitGTK without BiDi,
use `--engine webkit --webdriver http://127.0.0.1:4445 --set portable --count 28`
and `--set faults --count 5`. Report excluded network and console cases.
See the [runner contract](../../docs/scenarios.md) for capability handling.

## What To Measure

For each run, record:

- `success`
- `duration_ms`
- `tool_calls`
- `input_tokens` and `output_tokens`

If exact token usage is unavailable, record:

- `input_chars`
- `output_chars`

The harness will estimate tokens as `ceil(chars / 4)` and mark those runs as estimated.

### Playwright CLI mode

To compare against the Playwright CLI binary, use:

```bash
./tools/benchmark/run-bench-playwright-cli.sh
```

For session-reuse runs (approximate real-agent loop):

```bash
BENCH_MODE=warm ./tools/benchmark/run-bench-playwright-cli.sh
```

For reproducible runs, pin the Playwright CLI package instead of relying on
`latest`:

```bash
PWCLI_PACKAGE=@playwright/cli@<version> TRIALS=7 SKIP_PUBLIC=1 \
  ./tools/benchmark/run-bench-playwright-cli.sh

PWCLI_PACKAGE=@playwright/cli@<version> BENCH_MODE=warm TRIALS=7 SKIP_PUBLIC=1 \
  ./tools/benchmark/run-bench-playwright-cli.sh
```

Note: the benchmark measures the bytes/latency of the `open` (cold) / `goto` (warm) command only. In Playwright CLI, these commands already include an automatic snapshot in their normal output, so no explicit `snapshot` command is executed in the harness.

Benchmark outputs are written to:

- `tools/benchmark/results-cli.md` / `tools/benchmark/results-cli.json`
- `tools/benchmark/results-cli-warm.md` / `tools/benchmark/results-cli-warm.json`
- `tools/benchmark/badges-cli/tokens.json`
- `tools/benchmark/badges-cli/latency.json`

### Concrete Playwright CLI benchmark protocol

Use the official Playwright Agent CLI documentation as the command source:

- <https://playwright.dev/agent-cli/introduction>
- <https://playwright.dev/agent-cli/capabilities>

Run command-surface checks first, so the benchmark is not comparing invented or
undocumented names:

```bash
GOCACHE=/tmp/go-build go test ./cmd \
  -run 'TestPlaywrightCompatCommandsRegistered|TestPlaywrightCompatFlagsRegistered'
```

Then run the same site set in both modes:

```bash
PWCLI_PACKAGE=@playwright/cli@<version> TRIALS=7 SKIP_PUBLIC=1 \
  ./tools/benchmark/run-bench-playwright-cli.sh

PWCLI_PACKAGE=@playwright/cli@<version> BENCH_MODE=warm TRIALS=7 SKIP_PUBLIC=1 \
  ./tools/benchmark/run-bench-playwright-cli.sh
```

Keep these invariants fixed for every published comparison:

- same machine, CPU governor, OS, and Chrome installation
- same `PWCLI_PACKAGE`
- same `TRIALS`, `BENCH_SITES`, `SKIP_PUBLIC`, and fixture files
- cold and warm results reported separately
- no extra Playwright `snapshot` command after `open` / `goto`
- median values reported, with raw JSON kept for audit

Treat the microbenchmark as a payload/latency/RSS comparison. For serious
agent-level claims, use the suite JSON format below and record task success,
tool calls, and token usage per task.

## Suite Format

Use one JSON file containing:

- suite metadata
- task definitions
- all runs

See [sample-suite.json](sample-suite.json).

Each run should represent one attempt of one task with one pairing:

- `agent`: `codex` or `claude-code`
- `browser`: `ghostchrome` or `playwright`

Example run:

```json
{
  "task_id": "find-price",
  "agent": "codex",
  "browser": "ghostchrome",
  "success": true,
  "duration_ms": 3200,
  "tool_calls": 4,
  "input_tokens": 1300,
  "output_tokens": 250
}
```

## Recommended Protocol

Use the same machine, network, and target URLs for every run.

Run each task at least 5 times for each pairing:

- `codex + ghostchrome`
- `codex + playwright`
- `claude-code + ghostchrome`
- `claude-code + playwright`

Keep the task prompts identical across pairings.

For Playwright CLI mode, pairings should use the same site fixture set and the same
`TRIALS`, `BENCH_SITES`, and fixture server if used.

Recommended task groups:

1. Inspection
2. Ecommerce navigation
3. Interaction

Recommended tasks:

1. Open the home page and list the main interactive elements.
2. Detect console and network errors after load.
3. Find a product and return price + URL.
4. Dismiss the cookie banner and re-extract the useful DOM.
5. Add one product to cart and report the final counter.

## Run The Comparator

```bash
go run ./tools/benchmark/cmd/benchcmp --input tools/benchmark/sample-suite.json
```

Write Markdown and JSON outputs:

```bash
go run ./tools/benchmark/cmd/benchcmp \
  --input tools/benchmark/my-suite.json \
  --markdown-out tools/benchmark/latest-report.md \
  --json-out tools/benchmark/latest-report.json
```

## Score Model

The default composite score is:

- `50%` success rate
- `25%` tokens per success
- `15%` median duration
- `10%` median tool calls

The report gives you:

- overall scoreboard
- winner by agent
- per-task comparison

## How To Collect Tokens

Preferred order:

1. Exact usage reported by the agent runtime or API.
2. Exact usage exported from CLI logs or traces.
3. Character-based estimate if exact usage is unavailable.

Do not mix measurement methods across pairings unless you have to. If one agent only gives estimates, record that in the run notes and keep the comparison honest.
