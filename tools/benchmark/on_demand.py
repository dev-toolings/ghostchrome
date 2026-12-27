#!/usr/bin/env python3
"""Compare ten isolated MCP clients and ten idle / wake cycles on a local fixture."""
import argparse
from concurrent.futures import ThreadPoolExecutor
import contextlib
import http.client
import json
import math
import os
from pathlib import Path
import platform
import shutil
import signal
import statistics
import subprocess
import tempfile
import threading
import time
import urllib.parse

from scenario_mcp import Client
from scenarios import Handler, Server, check, step


def process_stats(pids):
    rows = subprocess.check_output(["ps", "-axo", "pid=,ppid=,rss=,time="], text=True)
    by_pid = {}
    for line in rows.splitlines():
        p, parent, rss, cpu = line.split()
        seconds = sum(float(n) * 60 ** i for i, n in enumerate(reversed(cpu.replace("-", ":").split(":"))))
        if platform.system() == "Linux" and int(p) in pids:
            try:
                fields = Path("/proc", p, "stat").read_text().rsplit(")", 1)[1].split()
                seconds = (int(fields[11]) + int(fields[12])) / os.sysconf("SC_CLK_TCK")
            except FileNotFoundError:
                continue
        by_pid[int(p)] = (int(parent), int(rss), seconds)
    alive = pids.intersection(by_pid)
    tree = set(alive)
    while True:
        children = {p for p, row in by_pid.items() if row[0] in tree} - tree
        if not children:
            break
        tree.update(children)
    return dict(pids=sorted(alive), count=len(alive), rss_kib=sum(by_pid[p][1] for p in alive),
                cpu_ms=round(sum(by_pid[p][2] * 1000 for p in alive), 3),
                children=len(tree - alive), child_kib=sum(by_pid[p][1] for p in tree - alive)), tree


def child_rss(pids):
    """Classify only the benchmark's descendants. Never print command lines."""
    groups = {k: {"count": 0, "rss_kib": 0} for k in ("browser", "renderer", "gpu", "other")}
    if not pids:
        return groups
    result = subprocess.run(["ps", "-ww", "-o", "rss=,command=", "-p", ",".join(map(str, sorted(pids)))],
                            capture_output=True, text=True, check=True)
    for row in result.stdout.splitlines():
        rss, command = row.split(None, 1)
        role = "other"
        if " --type=renderer" in command:
            role = "renderer"
        elif " --type=gpu-process" in command:
            role = "gpu"
        elif " --remote-debugging-port=" in command and " --type=" not in command and "leakless" not in command:
            role = "browser"
        groups[role]["count"] += 1
        groups[role]["rss_kib"] += int(rss)
    return groups


@contextlib.contextmanager
def stdio(binary, root, idle):
    env = dict(PATH=os.environ["PATH"], HOME=str(root), TMPDIR=str(root) + "/",
               GHOSTCHROME_ISOLATED="true", GHOSTCHROME_HEADLESS="true",
               GHOSTCHROME_IDLE_TIMEOUT=idle, GHOSTCHROME_MCP_PREWARM="false")
    p = subprocess.Popen([binary], cwd=root, env=env, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                         text=True, stderr=subprocess.DEVNULL)
    c = Client(p)
    try:
        c.init()
        tools = c.get(c.send("tools/list", {}))["result"]["tools"]
        assert "scenario" in {x["name"] for x in tools}
        yield p.pid, lambda args: c.get(c.call("scenario", **args))["result"]
    finally:
        p.stdin.close()
        try:
            code = p.wait(timeout=30)
        except subprocess.TimeoutExpired:
            p.terminate()
            p.wait(timeout=20)
            raise
        c.thread.join(timeout=3)
        p.stdout.close()
        assert code == 0 and not c.thread.is_alive()


class HTTPClient:
    def __init__(self, base):
        state = json.loads((base / "connection.json").read_text())
        self.url = urllib.parse.urlsplit(state["url"])
        assert self.url.scheme == "http" and self.url.hostname == "127.0.0.1"
        self.headers = {"Content-Type": "application/json", "Accept": "application/json, text/event-stream",
                        "Authorization": "Bearer " + (base / "token").read_text().strip()}
        self.serial = 0

    def request(self, method, params, notify=False, allow_cancel=False):
        self.serial += 1
        serial = self.serial
        data = {"jsonrpc": "2.0", "method": method, "params": params}
        if not notify:
            data["id"] = serial
        conn = http.client.HTTPConnection(self.url.hostname, self.url.port, timeout=30)
        try:
            conn.request("POST", self.url.path, body=json.dumps(data), headers=self.headers)
            r = conn.getresponse()
            raw = r.read()
            if notify:
                assert r.status in (200, 202, 204)
                return
            assert r.status == 200, (method, r.status)
            if method == "initialize":
                self.headers["Mcp-Session-Id"] = r.getheader("Mcp-Session-Id")
                assert self.headers["Mcp-Session-Id"]
            response = json.loads(raw)
            if allow_cancel and "error" in response:
                assert response["id"] == serial and "cancel" in response["error"]["message"].lower()
                return {"cancelled": True}
            assert response.get("id") == serial and "result" in response, method
            return response["result"]
        finally:
            conn.close()

    def close(self):
        conn = http.client.HTTPConnection(self.url.hostname, self.url.port, timeout=30)
        try:
            conn.request("DELETE", self.url.path, headers=self.headers)
            assert conn.getresponse().status == 204
        finally:
            conn.close()

    def start(self):
        init = self.request("initialize", dict(protocolVersion="2025-03-26", capabilities={},
                            clientInfo={"name": "loopback-tests", "version": "1"}))
        self.headers["MCP-Protocol-Version"] = init["protocolVersion"]
        self.request("notifications/initialized", {}, notify=True)
        assert "scenario" in {x["name"] for x in self.request("tools/list", {})["tools"]}
        return lambda args: self.request("tools/call", {"name": "scenario", "arguments": args})


def emit(**data):
    print(json.dumps(data), flush=True)


@contextlib.contextmanager
def activated(binary, idle):
    """Provision a test-only OS socket and never address an installed endpoint."""
    # Keep one executable path across runs. Only the home and socket are
    # disposable, so launchd never sees a fresh copy of the binary per test.
    binary = binary.resolve(strict=True)
    if not binary.is_file() or not os.access(binary, os.X_OK):
        raise ValueError("the supplied MCP binary must be executable")
    root = Path(tempfile.mkdtemp(prefix="gc-wake-", dir="/tmp")).resolve()
    base = root / ".ghostchrome/on-demand"
    env = {k: os.environ[k] for k in ("PATH", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS") if k in os.environ}
    env.update(HOME=str(root), TMPDIR=str(root) + "/", GHOSTCHROME_HEADLESS="true")
    if idle:
        env["GHOSTCHROME_IDLE_TIMEOUT"] = idle

    def manage(command):
        return subprocess.check_output([binary, command], cwd=root, env=env, timeout=60, text=True)

    try:
        manage("activate")
        try:
            assert json.loads(manage("ps"))["reason"] == json.loads(manage("gc"))["reason"] == "dormant"
            yield root, manage
        finally:
            manage("gc")
            deadline = time.monotonic() + 315
            while (base / "status.json").exists() and time.monotonic() < deadline:
                time.sleep(0.2)
            manage("deactivate")
            assert not base.exists() and json.loads(manage("ps"))["reason"] == "not-configured"
    finally:
        if not base.exists():
            shutil.rmtree(root)
        else:
            emit(phase="cleanup-needed", location=str(root))


def check_defaults(binary, server):
    with activated(binary, None) as (home, manage):
        base = home / ".ghostchrome/on-demand"
        client = HTTPClient(base)
        start = time.monotonic()
        call = client.start()
        seen = set()

        def verify_expiry(seconds, started, reason):
            current = json.loads(manage("ps"))
            assert current["reason"] == reason
            pid = current["pid"]
            assert pid not in seen
            _, owned = process_stats({pid})
            seen.update(owned)
            time.sleep(max(0, seconds - 3 - (time.monotonic() - started)))
            client.request("ping", {})
            assert json.loads(manage("ps"))["pid"] == pid
            deadline = started + seconds + 10
            while (base / "status.json").exists() and time.monotonic() < deadline:
                time.sleep(0.1)
            while process_stats(seen)[0]["count"] and time.monotonic() < deadline:
                time.sleep(0.1)
            elapsed = time.monotonic() - started
            left = process_stats(seen)[0]["count"]
            emit(phase=reason, target=seconds, seconds=round(elapsed, 2), pid=pid, remaining=left)
            assert seconds - 0.1 <= elapsed < seconds + 10 and not left
            assert json.loads(manage("gc"))["reason"] == "dormant"

        verify_expiry(30, start, "discovery")
        for i in range(2):
            r = call({"steps": [step("navigate", url=server.base + "/isolated", expect=check("title", value="Clean"))]})
            end = time.monotonic()
            assert not r.get("isError") and json.loads(r["content"][0]["text"].rsplit("\n", 1)[-1])["passed"]
            if not i:
                verify_expiry(300, end, "warm")
        assert json.loads(manage("ps"))["pid"] not in seen
        client.close()
        emit(phase="reconnected", passed=True)


def sample_renderers(server, group, pool, sample):
    """Hold live navigations only after both timed measurements have finished."""
    arrived, release = threading.Event(), threading.Event()
    waiting = 0

    class LivePage(Handler):
        def do_GET(self):
            nonlocal waiting
            if self.path == "/live":
                with server.lock:
                    waiting += 1
                    if waiting >= len(group):
                        arrived.set()
                release.wait(timeout=10)
            super().do_GET()

    server.RequestHandlerClass = LivePage
    steps = [step("navigate", url=server.base + "/live", expect=check("title", value="Clean"))]
    jobs = [pool.submit(call, {"steps": steps}) for call in group]
    try:
        assert arrived.wait(timeout=10)
        time.sleep(0.5)
        emit(phase="live", parallel=waiting, **sample())
    finally:
        release.set()
        server.RequestHandlerClass = Handler
    for job in jobs:
        assert not job.result(timeout=15).get("isError")


def run(args, server, temp):
    clients, all_pids, servers = [], set(), set()
    base = args.home / ".ghostchrome/on-demand" if args.home else None

    def sample():
        if base:
            try:
                servers.add(json.loads((base / "status.json").read_text())["pid"])
            except FileNotFoundError:
                pass
        s, live = process_stats(servers)
        if args.parallel and s["children"]:
            s["by_role"] = child_rss(live - servers)
        all_pids.update(live)
        return s

    wall = time.monotonic()
    with contextlib.ExitStack() as stack:
        for i in range(args.count):
            if base:
                call = HTTPClient(base).start()
            else:
                root = temp / str(i)
                root.mkdir()
                pid, call = stack.enter_context(stdio(args.binary.resolve(), root, args.idle))
                servers.add(pid)
            clients.append(call)
        initial = sample()
        emit(phase="listed", elapsed_ms=round((time.monotonic() - wall) * 1000, 3), **initial)
        time.sleep(args.first_pause)
        quiet = sample()
        emit(phase="unused", **quiet)
        if base:
            assert quiet["count"] == 0
        steps = [step("navigate", url=server.base + "/isolated", expect=check("title", value="Clean"))]
        latencies, warm, cpu = [], [], []

        def exercise(call):
            start = time.monotonic()
            r = call({"steps": steps})
            ms = round((time.monotonic() - start) * 1000, 3)
            assert not r.get("isError") and json.loads(r["content"][0]["text"].rsplit("\n", 1)[-1])["passed"]
            return ms

        if args.parallel:
            pool = stack.enter_context(ThreadPoolExecutor(max_workers=args.count))
            groups, dispatch = [clients], pool.map
        else:
            groups, dispatch = [[call] for call in clients], map
        for i, group in enumerate(groups):
            before = sample()
            start = time.monotonic()
            latencies.extend(dispatch(exercise, group))
            total = round((time.monotonic() - start) * 1000, 3)
            active = sample()
            warm.extend(dispatch(exercise, group))
            again = sample()
            cpu.append(round(again["cpu_ms"] - before["cpu_ms"], 3))
            if args.parallel:
                emit(phase="batch", total_ms=total, wake_ms=latencies, warm_ms=warm, after_warm=again)
                sample_renderers(server, group, pool, sample)
            time.sleep(args.pause)
            at_rest = sample()
            emit(phase="cycle", cycle=i+1, ms=total if args.parallel else latencies[-1],
                 warm_ms=max(warm) if args.parallel else warm[-1], cpu_ms=cpu[-1],
                 active=active, idle=at_rest)
            assert active["count"] == (1 if base else args.count)
            assert not at_rest["children"] and (not base or not at_rest["count"])
        assert not server.orders and not server.mixed
        for label, obs in [("wake_ms", latencies), ("warm_ms", warm), ("active_server_cpu_ms", cpu)]:
            emit(phase=label, median=statistics.median(obs), p95=sorted(obs)[math.ceil(len(obs)*.95)-1])
    leftover, _ = process_stats(all_pids)
    emit(phase="closed", remaining=leftover["count"])
    assert not leftover["count"]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    source = parser.add_mutually_exclusive_group(required=True)
    source.add_argument("--binary", type=Path)
    source.add_argument("--activated-binary", type=Path, help="Provision a disposable user socket")
    parser.add_argument("--count", type=int, default=10)
    parser.add_argument("--first-pause", type=float, default=32)
    parser.add_argument("--pause", type=float, default=6)
    parser.add_argument("--idle", default="1s")
    parser.add_argument("--parallel", action="store_true", help="Run the same calls in one concurrent batch")
    parser.add_argument("--defaults", action="store_true", help="Verify actual 30 and 300 second expiry and reconnect")
    args = parser.parse_args()
    if args.defaults and (not args.activated_binary or args.parallel):
        parser.error("--defaults requires --activated-binary without --parallel")
    if args.parallel and args.count > 10:
        parser.error("--parallel can sample at most 10 simultaneous live contexts")
    if not 1 <= args.count <= 30 or args.first_pause < 0 or args.pause < 0:
        parser.error("invalid sample settings")
    with Server() as server, tempfile.TemporaryDirectory(prefix="gc-wake-") as home:
        worker = threading.Thread(target=server.serve_forever, daemon=True)
        worker.start()
        try:
            if args.defaults:
                check_defaults(args.activated_binary, server)
                return
            args.home = None
            with contextlib.ExitStack() as stack:
                if args.activated_binary:
                    args.home, _ = stack.enter_context(activated(args.activated_binary, args.idle))
                run(args, server, Path(home).resolve())
        finally:
            server.shutdown()
            worker.join()


if __name__ == "__main__":
    def stop(*_):
        raise SystemExit(130)
    signal.signal(signal.SIGTERM, stop)
    signal.signal(signal.SIGHUP, stop)
    main()
