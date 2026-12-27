#!/usr/bin/env python3
"""Prove concurrent MCP isolation and cancellation using only a disposable socket."""
import argparse
from concurrent.futures import ThreadPoolExecutor
import json
from pathlib import Path
import signal
import threading
import time

from on_demand import activated, emit, HTTPClient, process_stats
from scenarios import Server, check, step


def tool(c, name, **args):
    return c.request("tools/call", {"name": name, "arguments": args}, allow_cancel=True)


def payload(r):
    return json.loads(r["content"][0]["text"].rsplit("\n", 1)[-1])


def checked(c, name, **args):
    r = tool(c, name, **args)
    assert not r.get("isError"), name
    return payload(r)


def run(binary, server):
    with activated(binary, "15s") as (root, manage), ThreadPoolExecutor(max_workers=10) as pool:
        base = root / ".ghostchrome/on-demand"
        clients = [HTTPClient(base) for _ in range(10)]
        list(pool.map(lambda c: c.start(), clients))
        status = json.loads(manage("ps"))
        assert status["sessions"] == len(clients)
        pid = status["pid"]

        def order(name, wait=False):
            steps = [step("navigate", url=server.base + "/" + name, expect=check("title", value="Clean")),
                     step("click", "#buy", check("response", method="POST", path="/save", status=201))]
            if wait:
                steps.append(step("expect", expect=check("text", "#status", "never"), timeout_ms=20000))
            return steps

        def run_client(i):
            return checked(clients[i], "scenario", steps=order(f"case-{i}"))["passed"]

        assert all(pool.map(run_client, range(len(clients))))
        with server.lock:
            assert not server.mixed and len(server.orders) == 10 and set(server.orders.values()) == {1}
        emit(phase="ten-parallel", pid=pid, isolated=True)

        first, peer = clients[:2]
        a, b = [checked(c, "snapshot", url=server.base + "/" + name, bound_refs=True)
                for c, name in [(first, "one"), (peer, "two")]]
        assert a["page"]["title"] == b["page"]["title"] == "Clean"
        refs = a["dom"]["refs"]
        assert refs and b["dom"]["refs"] and set(refs).isdisjoint(b["dom"]["refs"])
        assert tool(peer, "click", ref=next(iter(refs)))["isError"]
        assert all("/one" not in request["url"] for request in b["network"])
        assert any("/two" in request["url"] for request in b["network"])
        witness = checked(peer, "tabs", action="list")
        assert len(witness) == 1
        assert tool(first, "scenario", steps=[])["isError"]
        _, owned = process_stats({pid})

        def pending(c, name):
            response = pool.submit(tool, c, "scenario", steps=order(name, True), timeout_ms=23000)
            deadline = time.monotonic() + 10
            while time.monotonic() < deadline:
                with server.lock:
                    if server.orders[name] == 1:
                        return response
                time.sleep(0.01)
            raise RuntimeError("waiting call did not start")

        left = pending(clients[2], "cancel")
        right = pending(clients[3], "disconnect")
        assert clients[2].serial == clients[3].serial
        s = json.loads(manage("gc"))
        assert s["pid"] == pid and s["active_calls"] == 2 and s["collected"] == 0
        start = time.monotonic()
        clients[2].request("notifications/cancelled", {"requestId": clients[2].serial}, notify=True)
        result = left.result(timeout=5)
        assert result.get("cancelled") or result.get("isError") and payload(result)["code"] == "cancelled"
        assert not right.done() and json.loads(manage("ps"))["active_calls"] == 1
        emit(phase="cancel", elapsed_ms=round(1000 * (time.monotonic() - start), 2), peer_active=True)
        clients[3].close()
        result = right.result(timeout=5)
        assert result.get("cancelled") or result.get("isError") and payload(result)["code"] == "cancelled"
        first.close()
        assert checked(peer, "tabs", action="list")[0]["target_id"] == witness[0]["target_id"]
        assert checked(peer, "scenario", current=True, steps=[step("expect", expect=check("url", value="/two"))])["passed"]
        assert not tool(peer, "tabs", action="close", index=0).get("isError")
        with server.lock:
            assert not server.mixed and len(server.orders) == 12 and set(server.orders.values()) == {1}
        for i, client in enumerate(clients):
            if i not in (0, 3):
                client.close()
        deadline = time.monotonic() + 10
        while process_stats(owned)[0]["count"] and time.monotonic() < deadline:
            time.sleep(0.1)
        assert not process_stats(owned)[0]["count"]
        emit(phase="disconnect", preserved=True, duplicate_writes=0, remaining=0)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", type=Path, required=True)
    args = parser.parse_args()
    with Server() as server:
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            run(args.binary, server)
        finally:
            server.shutdown()
            thread.join()


if __name__ == "__main__":
    def stop(*_):
        raise SystemExit(130)
    signal.signal(signal.SIGHUP, stop)
    signal.signal(signal.SIGTERM, stop)
    main()
