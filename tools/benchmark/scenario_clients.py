#!/usr/bin/env python3
"""Replay a five-step order through the CLI, MCP, JSONL and both real SDKs."""
import argparse
import collections
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import threading

from scenarios import Server, check, step
from scenario_mcp import isolated


def order(base, name):
    return [
        step("navigate", url=base + "/" + name, expect=check("title", value="Clean")),
        step("click", "testid=pay", check("response", method="POST", path="/save", status=201)),
        step("expect", expect=check("exact_text", "#status", "Saved " + name)),
        step("expect", expect=check("requests", method="POST", path="/save", value="1")),
        step("navigate", url=base + "/ledger/" + name, expect=check("exact_text", "output", "1")),
    ]


def exercise(cli, mcp, server, root):
    examples = Path(__file__).resolve().parents[2] / "sdk" / "examples"
    env = dict(PATH=os.environ["PATH"], HOME=str(root), TMPDIR=str(root) + "/", GHOSTCHROME_NO_DAEMON="1",
               GHOSTCHROME_BIN=str(cli), PYTHONDONTWRITEBYTECODE="1")

    def invoke(cmd, payload=""):
        proc = subprocess.run(cmd, input=payload, env=env, cwd=root, text=True, capture_output=True, timeout=60)
        if proc.returncode:
            raise RuntimeError(f"fixture client {Path(cmd[0]).name} exited with code {proc.returncode}")
        return json.loads(proc.stdout)

    want = collections.Counter()
    for name in ["cli", "jsonl", "python", "typescript", "mcp"]:
        case = "order-" + name
        url = server.base + "/" + case
        args = {"steps": order(server.base, case)}
        if name == "cli":
            report = invoke([cli, "test", "-", "--json"], json.dumps(args))["results"][0]
        elif name == "jsonl":
            request = {"id": "test", "op": "scenario", "args": args}
            report = invoke([cli, "agent"], json.dumps(request) + "\n")["result"]
        elif name == "mcp":
            with isolated([mcp], root) as client:
                report = client.result(client.call("scenario", **args))
        elif name == "typescript":
            report = invoke(["bun", examples / "typescript" / "scenario.ts", url])
        else:
            report = invoke([sys.executable, examples / "python" / "scenario.py", url])
        count = report["steps"] if isinstance(report["steps"], int) else len(report["steps"])
        assert report["passed"] and count == 5
        want[case] = 1
        assert server.orders == want and not server.mixed
        print(json.dumps({"client": name, "verified_steps": count, "orders": server.orders[case]}), flush=True)

    recording = [
        dict(op="navigate", args=dict(url=server.base + "/ignored")),
        dict(op="type", args=dict(target="#name", text="private fixture value")),
        dict(op="click", args=dict(target="@2")),
    ]
    doc = invoke([cli, "test", "import", "-", "--expect-text", "{{expected}}"],
                 "".join(json.dumps(event) + "\n" for event in recording))
    serialized = json.dumps(doc)
    assert "private fixture value" not in serialized and server.base not in serialized and "@2" not in serialized
    data = root / "data.json"
    data.write_text(json.dumps(dict(url_1=server.base + "/order-import", target_1="testid=pay",
                                    input_1="New", expected="Saved order-import")), encoding="utf-8")
    report = invoke([cli, "test", "-", "--data", data, "--json"], serialized)
    want["order-import"] = 1
    assert report["passed"] == 1 and server.orders == want and not server.mixed
    print(json.dumps({"client": "import", "orders": 1, "recorded_values_retained": False}))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", type=Path, required=True)
    parser.add_argument("--mcp", type=Path, required=True)
    args = parser.parse_args()
    with Server() as server, tempfile.TemporaryDirectory(prefix="gc-test-clients-") as home:
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            exercise(args.binary.resolve(), args.mcp.resolve(), server, Path(home).resolve())
        finally:
            server.shutdown()
            thread.join()


if __name__ == "__main__":
    main()
