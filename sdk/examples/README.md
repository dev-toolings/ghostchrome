# examples

Runnable end-to-end examples driving the local `ghostchrome` binary through the
TypeScript and Python SDKs.

The [TypeScript](typescript/scenario.ts) and [Python](python/scenario.py)
order examples run in fresh contexts. Run them with a temporary local
fixture from the repository root.

```bash
go build -o .local/bin/ghostchrome ./cmd/ghostchrome
go build -o .local/bin/ghostchrome-mcp ./cmd/ghostchrome-mcp
python3 tools/benchmark/scenario_clients.py --binary .local/bin/ghostchrome --mcp .local/bin/ghostchrome-mcp
```

The Chronovet examples attach to an already running Chrome via `--connect=auto`.
Start one first.

```bash
google-chrome --headless=new --remote-debugging-port=9222 \
  --user-data-dir=/tmp/gc-profile about:blank &
```

Build the binary from the repo root:

```bash
go build -o .local/bin/ghostchrome ./cmd/ghostchrome
```

## TypeScript

```bash
GHOSTCHROME_BIN="$PWD/.local/bin/ghostchrome" \
  bun run sdk/examples/typescript/chronovet.ts
# optional: pass a different URL
GHOSTCHROME_BIN="$PWD/.local/bin/ghostchrome" \
  bun run sdk/examples/typescript/chronovet.ts https://example.com
```

## Python

```bash
GHOSTCHROME_BIN="$PWD/.local/bin/ghostchrome" \
  python3 sdk/examples/python/chronovet.py
GHOSTCHROME_BIN="$PWD/.local/bin/ghostchrome" \
  python3 sdk/examples/python/chronovet.py https://example.com
```

## Environment variables

| Var | Default | Meaning |
|---|---|---|
| `GHOSTCHROME_BIN` | `ghostchrome` | Path to the binary the SDK spawns as the JSONL agent |
| `GHOSTCHROME_CONNECT` | `--connect=auto` | Connection flag forwarded to `ghostchrome agent` |

Both examples navigate to `https://www.chronovet.fr/` by default, extract a
skeleton accessibility tree, and print the first interactive `@refs`.
