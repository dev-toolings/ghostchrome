#!/usr/bin/env python3
"""Exercise the actual MCP transport, including cancellation and abrupt client EOF."""
import argparse
from contextlib import contextmanager
import itertools
import json
import math
import os
from pathlib import Path
import queue
import statistics
import subprocess
import tempfile
import threading
import time

from scenarios import Server, check, step


def process_tree(pid):
    pairs = subprocess.check_output(["ps", "-axo", "pid=,ppid="], text=True)
    links = {int(p): int(pp) for p, pp in (row.split() for row in pairs.splitlines())}
    seen = {pid}
    while True:
        new = {p for p, pp in links.items() if pp in seen} - seen
        if not new:
            return set(links), seen
        seen.update(new)


class Client:
    def __init__(self, process):
        self.process = process
        self.ids = itertools.count(1)
        self.messages = queue.Queue()
        self.pending = {}
        self.thread = threading.Thread(target=self.read, daemon=True)
        self.thread.start()

    def read(self):
        for line in self.process.stdout:
            if line.startswith("{"):
                self.messages.put(json.loads(line))
        self.messages.put(None)

    def send(self, method, params, notify=False):
        msg = dict(jsonrpc="2.0", method=method, params=params)
        if not notify:
            msg["id"] = str(next(self.ids))
        self.process.stdin.write(json.dumps(msg) + "\n")
        self.process.stdin.flush()
        return msg.get("id")

    def get(self, identifier, timeout=30):
        deadline = time.monotonic() + timeout
        while identifier not in self.pending:
            entry = self.messages.get(timeout=max(0, deadline - time.monotonic()))
            if entry is None:
                raise RuntimeError("unexpected server EOF")
            if "id" in entry:
                self.pending[entry["id"]] = entry
        return self.pending.pop(identifier)

    def call(self, name, **args):
        return self.send("tools/call", {"name": name, "arguments": args})

    def result(self, identifier, timeout=30):
        response = self.get(identifier, timeout)
        assert "error" not in response
        result = response["result"]
        return json.loads(result["content"][0]["text"].rsplit("\n", 1)[-1])

    def init(self):
        info = dict(protocolVersion="2025-03-26", capabilities={}, clientInfo={"name": "loopback-tests", "version": "1"})
        hello = self.get(self.send("initialize", info))
        assert "result" in hello
        self.send("notifications/initialized", {}, notify=True)


@contextmanager
def isolated(command, root):
    env = dict(PATH=os.environ["PATH"], HOME=str(root), TMPDIR=str(root) + "/",
               GHOSTCHROME_ISOLATED="true", GHOSTCHROME_HEADLESS="true", GHOSTCHROME_MCP_PREWARM="false")
    p = subprocess.Popen(command, cwd=root, env=env, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                         text=True, stderr=subprocess.DEVNULL)
    client = Client(p)
    try:
        client.init()
        yield client
    finally:
        _, pids = process_tree(p.pid)
        p.stdin.close()
        try:
            rc = p.wait(timeout=30)
        except subprocess.TimeoutExpired:
            p.terminate()
            p.wait(timeout=30)
            raise
        client.thread.join(timeout=3)
        p.stdout.close()
        deadline = time.monotonic() + 10
        while pids.intersection(process_tree(p.pid)[0]):
            if time.monotonic() >= deadline:
                raise RuntimeError("dedicated test processes still running")
            time.sleep(0.1)
        assert rc == 0 and not client.thread.is_alive()


def waiting_peer(client, server, name):
    steps = [
        step("navigate", url=server.base + "/" + name),
        step("click", "#buy", check("response", method="POST", path="/save", status=201)),
        step("expect", expect=check("text", "#status", "never"), timeout_ms=30000),
    ]
    peer = client.call("scenario", steps=steps, timeout_ms=45000)
    deadline = time.monotonic() + 15
    while time.monotonic() < deadline:
        with server.lock:
            if server.orders[name] == 1:
                return peer
        time.sleep(0.01)
    raise RuntimeError("waiting peer did not commit")


def run(client, server, rounds, count):
    client.get(client.call("snapshot", url=server.base + "/witness"))
    tabs = client.result(client.call("tabs", action="list"))
    assert len(tabs) == 1 and tabs[0]["active"]
    witness = tabs[0]["target_id"]
    fast = [step("navigate", url=server.base + "/independent", expect=check("title", value="Clean"))]

    def probe():
        started = time.monotonic()
        result = client.result(client.call("scenario", steps=fast), timeout=10)
        assert result["passed"]
        return round((time.monotonic() - started) * 1000, 3)

    for _ in range(5):
        probe()
    samples = [[], []]
    for i in range(rounds):
        for active in ([False, True] if i % 2 == 0 else [True, False]):
            name = f"peer-{i}"
            if active:
                peer = waiting_peer(client, server, name)
            timings = [probe() for _ in range(count)]
            samples[int(active)].extend(timings)
            row = dict(round=i, waiting=active, ms=timings)
            if active:
                started = time.monotonic()
                client.send("notifications/cancelled", {"requestId": peer}, notify=True)
                reply = client.get(peer, 5)
                row["cancel_ms"] = round((time.monotonic() - started) * 1000, 3)
                if "result" in reply:
                    payload = reply["result"]
                    assert payload.get("isError")
                    report = json.loads(payload["content"][0]["text"].rsplit("\n", 1)[-1])
                    assert report["code"] == "cancelled"
                else:
                    assert "cancel" in reply["error"]["message"].lower()
                with server.lock:
                    assert server.orders[name] == 1 and server.mixed == 0
            print(json.dumps(row), flush=True)
    remaining = client.result(client.call("tabs", action="list"))
    assert len(remaining) == 1 and remaining[0]["target_id"] == witness
    report = client.result(client.call("scenario", current=True, steps=[
        step("expect", expect=check("url", value="/witness"))]))
    assert report["passed"]
    assert not client.get(client.call("tabs", action="close", index=0))["result"].get("isError")
    p95 = [sorted(s)[math.ceil(len(s) * .95) - 1] for s in samples]
    return dict(p95=p95, median=[statistics.median(s) for s in samples],
                p95_delta_percent=round((p95[1] / p95[0] - 1) * 100, 2))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", type=Path, required=True)
    parser.add_argument("--rounds", type=int, default=4)
    parser.add_argument("--count", type=int, default=30)
    args = parser.parse_args()
    if not (1 <= args.rounds <= 100 and 1 <= args.count <= 100):
        parser.error("rounds and count must each be between 1 and 100")
    with Server() as server, tempfile.TemporaryDirectory(prefix="gc-mcp-isolation-") as home:
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            with isolated([args.binary.resolve()], Path(home).resolve()) as client:
                results = run(client, server, args.rounds, args.count)
                waiting_peer(client, server, "eof")
                closing = time.monotonic()
            results["eof_ms"] = round((time.monotonic() - closing) * 1000, 3)
            assert server.orders["eof"] == 1 and not server.mixed
            print(json.dumps(results), flush=True)
        finally:
            server.shutdown()
            thread.join()


if __name__ == "__main__":
    main()
