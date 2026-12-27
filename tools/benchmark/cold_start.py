#!/usr/bin/env python3
"""Alternate two stdio MCP binaries with a new process and profile on every trial."""
import argparse
import hashlib
import http.server
import json
import math
from pathlib import Path
import statistics
import tempfile
import threading
import time

from scenario_mcp import isolated


PAGE = ("<!doctype html><meta charset=utf-8><title>Measure</title><link rel=icon href=data:,>"
        + "".join(f"<button>Action {j}</button>" for j in range(100))).encode()


class Fixture(http.server.BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_GET(self):
        self.send_response(200)
        self.send_header("Content-Type", "text/html")
        self.send_header("Cache-Control", "no-store")
        self.send_header("Content-Length", str(len(PAGE)))
        self.end_headers()
        self.wfile.write(PAGE)


def trial(binary, url):
    with tempfile.TemporaryDirectory(prefix="gc-cold-") as home:
        root = Path(home).resolve()
        start = time.perf_counter_ns()
        with isolated([binary], root) as client:
            ready = time.perf_counter_ns()
            reply = client.result(client.call("navigate", url=url, wait="load"))
            loaded = time.perf_counter_ns()
            assert reply["title"] == "Measure"
            snapshot = client.result(client.call("snapshot", level="content"))
            captured = time.perf_counter_ns()
            assert snapshot["summary"]["interactive_count"] == 100
            tabs = client.result(client.call("tabs", action="list"))
            assert len(tabs) == 1 and tabs[0]["active"]
            close = client.get(client.call("tabs", action="close", index=tabs[0]["index"]))["result"]
            assert not close.get("isError") and "Chrome quit" in close["content"][0]["text"]
        return dict(init=(ready - start) / 1e6, navigate=(loaded - ready) / 1e6,
                    first_load=(loaded - start) / 1e6, first_snapshot=(captured - start) / 1e6)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--before", type=Path, required=True)
    parser.add_argument("--after", type=Path, required=True)
    parser.add_argument("--rounds", default=30, type=int)
    parser.add_argument("--details", type=Path, required=True)
    args = parser.parse_args()
    if not 1 <= args.rounds <= 500:
        parser.error("expected 1 to 500 rounds")
    binaries = {"before": args.before.resolve(strict=True), "after": args.after.resolve(strict=True)}
    digests = {name: hashlib.sha256(path.read_bytes()).hexdigest() for name, path in binaries.items()}
    print(json.dumps(digests), flush=True)
    timings = {name: [] for name in binaries}
    args.details.touch(mode=0o600, exist_ok=False)
    with http.server.ThreadingHTTPServer(("127.0.0.1", 0), Fixture) as server, args.details.open("a") as out:
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            for i in range(args.rounds):
                for name in (binaries if i % 2 == 0 else reversed(binaries)):
                    result = trial(binaries[name], f"http://127.0.0.1:{server.server_port}/")
                    timings[name].append(result)
                    print(json.dumps(dict(driver=name, run=i, ms=result)), file=out, flush=True)
        finally:
            server.shutdown()
            thread.join()
    assert all(hashlib.sha256(path.read_bytes()).hexdigest() == digests[name] for name, path in binaries.items())
    for name, rows in timings.items():
        for key in rows[0]:
            values = sorted(r[key] for r in rows)
            print(json.dumps(dict(driver=name, measure=key, median_ms=statistics.median(values),
                                  p95_ms=values[math.ceil(0.95 * len(values)) - 1])))


if __name__ == "__main__":
    main()
