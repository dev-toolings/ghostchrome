#!/usr/bin/env python3
"""Exercise the scenario CLI against independent, loopback-only browser fixtures."""
import argparse
import collections
import http.server
import json
import math
import os
from pathlib import Path
import statistics
import subprocess
import tempfile
import threading
import time
import urllib.parse
import xml.etree.ElementTree as ET


HTML = """<!DOCTYPE html><meta charset="utf-8"><link rel="icon" href="data:,">
<title>Clean</title>
<input id="name" aria-label="Note"><input type="checkbox" id="ready" disabled>
<select id="pet"><option>Dog</option><option value="Cat">Cat label</option></select>
<button id="buy" data-testid="pay">Order</button>
<button id="delay" onclick="setTimeout(()=>this.innerText='Finished',40)">Start</button>
<button id="close" onclick="this.remove()">Remove</button>
<button id="start" onclick="location.hash='next';document.title='Next'">Next</button>
<button id="hover" onmouseenter="this.innerText='Hovered'">Hover</button>
<button id="open" onclick="window.open('/popup','_blank')">Open</button>
<ul><li>Apple</li><li>Orange</li></ul>
<div id="status">Idle</div>
<script>
const id = location.pathname.slice(1);
if (localStorage.getItem('who') || document.cookie) document.title = 'Crossed';
localStorage.setItem('who',id);
document.cookie = 'caseid=' + id + '; path=/';
const statusEl = document.querySelector('#status');
const buy = document.querySelector('#buy');
if (id.startsWith('reorder-')) {
  const row = document.querySelector('ul');
  row.appendChild(buy);
  setTimeout(()=>row.prepend(buy), 10);
}
buy.onclick = () => {
  buy.remove();
  fetch('/save?id='+id,{method:'POST'}).then(response => {
    if (response.status === 201) setTimeout(()=>statusEl.innerText='Saved '+id, 60);
  });
};
document.onkeydown = event => statusEl.innerText = event.key;
setTimeout(()=>document.querySelector('#ready').disabled=false,40);
</script>"""


class Server(http.server.ThreadingHTTPServer):
    request_queue_size = 64
    def __init__(self):
        super().__init__(("127.0.0.1", 0), Handler)
        self.orders = collections.Counter()
        self.mixed = 0
        self.lock = threading.Lock()
        self.base = f"http://127.0.0.1:{self.server_port}"


class Handler(http.server.BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_GET(self):
        body = HTML
        if self.path.startswith("/frame-"):
            body += """<iframe srcdoc="<button onclick='this.innerText=&quot;FrameOK&quot;'>Nested</button>"></iframe>"""
        if self.path.startswith("/shadow-"):
            body += """<section id="host"></section><script>
document.querySelector('#host').attachShadow({mode:'open'}).innerHTML =
'<button onclick="this.textContent=&quot;ShadowOK&quot;">Nested</button>';</script>"""
        if self.path.startswith("/upload-"):
            body += """<input type="file" id="file" onchange="document.title=this.files[0].name">"""
        if self.path == "/popup":
            body = "<title>Popup</title><p>Child</p>"
        if self.path.startswith("/throw-"):
            body += "<script>console.error('test error')</script>"
        if self.path.startswith("/hiddenproof-"):
            body += "<script>statusEl.hidden=true;statusEl.innerText='Saved '+id</script>"
        if self.path.startswith("/ambiguous-"):
            body += "<script>buy.after(buy.cloneNode(true))</script>"
        if self.path.startswith("/lie-"):
            body += "<script>buy.onclick=()=>statusEl.innerText='Saved '+id</script>"
        if self.path.startswith("/double-"):
            body += """<script>buy.addEventListener('click',()=>fetch('/save?id='+id,{method:'POST'}))</script>"""
        if self.path.startswith("/ledger/"):
            ident = self.path.rsplit("/", 1)[-1]
            with self.server.lock:
                body = f"<output>{self.server.orders[ident]}</output>"
        data = body.encode()
        self.send_response(200)
        self.send_header("Content-Type", "text/html;charset=utf-8")
        self.send_header("Cache-Control", "no-store")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_POST(self):
        uri = urllib.parse.urlsplit(self.path)
        if uri.path != "/save":
            self.send_error(404)
            return
        identifier = urllib.parse.parse_qs(uri.query)["id"][0]
        with self.server.lock:
            self.server.orders[identifier] += 1
            if self.headers.get("Cookie") != "caseid=" + identifier:
                self.server.mixed += 1
        if identifier.startswith("lost-"):
            self.close_connection = True
            return
        self.send_response(503 if identifier.startswith("reject-") else 201)
        self.end_headers()


def check(kind, target=None, value=None, **kwargs):
    if target is not None:
        kwargs["target"] = target
    if value is not None:
        kwargs["value"] = value
    return dict(kind=kind, **kwargs)


def step(op, target=None, expect=None, **kwargs):
    if target is not None:
        kwargs["target"] = target
    if expect is not None:
        kwargs["expect"] = expect
    return dict(op=op, **kwargs)


def journeys(upload):
    """The last ten cases are reserved for the validation pass."""
    def expect(*args):
        return step("expect", expect=check(*args))
    return [
        ("title", [expect("title", None, "Clean")]),
        ("text", [expect("text", None, "Orange")]),
        ("visible", [expect("visible", "#buy")]),
        ("hidden", [expect("hidden", "#missing")]),
        ("count", [expect("count", "li", "2")]),
        ("testid", [expect("visible", "testid=pay")]),
        ("role", [expect("visible", 'getByRole("button", { name: "Order" })')]),
        ("label", [expect("visible", 'getByLabel("Note")')]),
        ("name", [step("fill", "#name", check("value", "#name", "Fido"), value="Fido")]),
        ("choice", [step("select", "#pet", check("value", "#pet", "Cat"), value="Cat")]),
        ("check", [step("click", "#ready", check("checked", "#ready"))]),
        ("delay", [step("click", "#delay", check("exact_text", "#delay", "Finished"))]),
        ("close", [step("click", "#close", check("hidden", "#close"))]),
        ("hover", [step("hover", "#hover", check("text", "#hover", "Hovered"))]),
        ("enter", [step("press", value="Enter", expect=check("text", "#status", "Enter"))]),
        ("next", [step("click", "#start", check("title", None, "Next"))]),
        ("order", [step("click", "#buy", check("text", "#status", "Saved $id"))]),
        ("network", [step("click", "#buy", check("response", method="POST", path="/save", status=201)), expect("text", "#status", "Saved $id"),
                     step("expect", expect=check("requests", method="POST", path="/save", value="1"))]),
        ("console", [expect("no_console_errors")]),
        ("enabled", [expect("enabled", "#ready")]),
        ("frame", [step("frame", "iframe"), step("click", "button", check("text", "button", "FrameOK")), step("top", expect=check("title", value="Clean"))]),
        ("shadow", [step("click", "shadow=#host >> button", check("text", "shadow=#host >> button", "ShadowOK"))]),
        ("popup", [step("click", "#open"), step("popup", expect=check("title", value="Popup")), step("opener", expect=check("title", value="Clean"))]),
        ("upload", [step("upload", "#file", value=str(upload), expect=check("title", value=upload.name))]),
        ("reorder", [step("click", "testid=pay", check("hidden", "#buy")), expect("exact_text", "#status", "Saved $id")]),
        ("empty", [step("fill", "#name", value="Fido"), step("fill", "#name", check("value", "#name", ""), value="")]),
        ("bytext", [step("click", 'getByText("Remove")', check("count", "#close", "0"))]),
        ("typed", [step("fill", 'getByLabel("Note")', value="Pomme"), expect("value", "#name", "Pomme")]),
        ("escape", [step("press", value="Escape", expect=check("exact_text", "#status", "Escape"))]),
        ("mixed", [step("fill", "#name", value="Fox"), step("click", "#ready"), step("click", "#buy", check("text", "#status", "Saved $id")), expect("checked", "#ready")]),
    ]


def defects(base, portable=False):
    """Deliberate failures. The ledger reads server state independently of the UI."""
    action = step("click", "testid=pay", check("exact_text", "#status", "Saved $id"), timeout_ms=1000)
    ledger = step("navigate", url=base + "/ledger/$id", expect=check("exact_text", "output", "1"), timeout_ms=700)
    items = [
        ("lie", [action, ledger]),
        ("double", [action, ledger]),
        ("lost", [action, ledger]),
        ("ambiguous", [action]),
        ("hiddenproof", [step("expect", expect=check("text", "#status", "Saved $id"), timeout_ms=500)]),
    ]
    if not portable:
        items += [
            ("reject", [step("click", "#buy", check("response", method="POST", path="/save", status=201), timeout_ms=1000)]),
            ("throw", [step("expect", expect=check("no_console_errors"), timeout_ms=500)]),
        ]
    return items


def cases_for(server, items, run, start, size, wanted):
    batch = []
    for i in range(start, start + size):
        label, actions = items[i % len(items)]
        ident = f"{label}-{run}-{i}"
        if label == "double":
            wanted[ident] = 2
        if label in {"order", "network", "reorder", "mixed", "lost", "reject"}:
            wanted[ident] = 1
        steps = [dict(op="navigate", url=server.base + "/" + ident, expect=check("title", value="Clean"))]
        steps += json.loads(json.dumps(actions).replace("$id", ident))
        batch.append(dict(name=ident, steps=steps))
    return batch


def run_measured(cmd, payload, root, env):
    """Sample aggregate RSS of just this process tree. Shared pages count per process."""
    finish = threading.Event()
    peaks = {"tree_kib": 0, "driver_kib": 0, "samples": 0}
    def sample(pid):
        while not finish.is_set():
            lines = subprocess.check_output(["ps", "-axo", "pid=,ppid=,rss="], text=True)
            rows = {p: (pp, rss) for p, pp, rss in (map(int, row.split()) for row in lines.splitlines())}
            family = {pid}
            while True:
                children = {p for p, (pp, _) in rows.items() if pp in family} - family
                if not children:
                    break
                family.update(children)
            memory = [rows[p][1] for p in family if p in rows]
            peaks["tree_kib"] = max(peaks["tree_kib"], sum(memory))
            peaks["driver_kib"] = max(peaks["driver_kib"], rows.get(pid, (0, 0))[1])
            peaks["samples"] += 1
            finish.wait(.25)
    started = time.monotonic()
    with subprocess.Popen(cmd, cwd=root, env=env, text=True, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                          stderr=subprocess.PIPE) as proc:
        sampler = threading.Thread(target=sample, args=(proc.pid,), daemon=True)
        if os.name == "posix" and not env.get("WEBDRIVER_BENCH"):
            sampler.start()
        try:
            stdout, _ = proc.communicate(payload)
        except BaseException:
            if proc.poll() is None:
                proc.terminate()
                proc.wait(timeout=30)
            raise
        finally:
            finish.set()
            if sampler.ident is not None:
                sampler.join()
    return proc.returncode, stdout, time.monotonic() - started, peaks


def measure(binary, engine, endpoint, workers, size, items, run, root, server, faults=False, details=None):
    wanted = collections.Counter()
    batch = cases_for(server, items, run, 0, size, wanted)
    junit = root / f"report-{run}.xml"
    cmd = [binary, "test", "-", "--workers", str(workers), "--engine", engine, "--json", "--junit", str(junit)]
    if faults:
        layout = root / f"report-{run}.svg"
        cmd.extend(["--failure-layout", str(layout)])
    if endpoint:
        cmd.extend(["--webdriver", endpoint])
    env = dict(PATH=os.environ["PATH"], HOME=str(root), TMPDIR=str(root) + "/", GHOSTCHROME_NO_DAEMON="1")
    if endpoint:
        env["WEBDRIVER_BENCH"] = "1"  # Services are not descendants of this process.
    code, stdout, wall, peaks = run_measured(cmd, json.dumps(batch), root, env)
    if not stdout:
        raise RuntimeError(f"CLI returned {code} without a suite")
    data = json.loads(stdout)
    assert len(data["results"]) == size and data["engine"] == engine
    assert (code == 0) == (data["failed"] == 0)
    assert [r["name"] for r in data["results"]] == [c["name"] for c in batch]
    xml = ET.parse(junit).getroot()
    assert int(xml.get("tests")) == size and int(xml.get("failures")) == data["failed"]
    failures = [(r["name"], r["code"], len(r["steps"])) for r in data["results"] if not r["passed"]]
    undetected = []
    if faults:
        assert ET.parse(layout).getroot().tag == "{http://www.w3.org/2000/svg}svg"
        assert "Saved" not in layout.read_text() and server.base not in layout.read_text()
        for r in data["results"]:
            label = r["name"].split("-")[0]
            expected_step = 3 if label in {"lie", "double"} else 2
            matches = sum(bool(el.get("matched")) for el in r.get("dom", []) if el["tag"] == "button")
            if (r["passed"] or len(r["steps"]) != expected_step or not r.get("hint") or
                (label == "ambiguous" and (matches != 2 or r["steps"][-1]["state"] != "not_sent")) or
                not r.get("dom") or r.get("cleanup_failed") or
                r.get("code") not in {"ambiguous_target", "timeout", "mismatch"}):
                undetected.append(r["name"])
    durations = sorted(r["duration_ms"] for r in data["results"])
    if details:
        with details.open("a", encoding="utf-8") as output:
            for record in data["results"]:
                print(json.dumps(dict(engine=engine, workers=workers, **record)), file=output)
    with server.lock:
        orders, mixed = server.orders.copy(), server.mixed
        server.orders.clear()
        server.mixed = 0
    return dict(engine=engine, workers=workers, count=size, failures=len(failures), examples=failures[:10],
                undetected=len(undetected), unexpected=undetected[:10], peaks=peaks,
                seconds=round(wall, 3), per_second=round(size / wall, 2), median_ms=statistics.median(durations),
                p95_ms=durations[math.ceil(0.95 * size) - 1], orders=sum(orders.values()),
                order_mismatches=len(orders - wanted) + len(wanted - orders), mixed=mixed)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", type=Path, required=True)
    parser.add_argument("--engine", choices=["chromium", "firefox", "webkit"], default="chromium")
    parser.add_argument("--webdriver")
    parser.add_argument("--workers", type=int, nargs="+", default=[1])
    parser.add_argument("--count", type=int, default=30)
    parser.add_argument("--details", type=Path, help="Create a new file of per-case JSONL results")
    parser.add_argument("--set", choices=["core", "all", "holdout", "accounts", "portable", "faults"], default="all")
    args = parser.parse_args()
    if not 1 <= args.count <= 10000:
        parser.error("--count must be in [1,10000]")
    bad = False
    if args.details:
        args.details.touch(mode=0o600, exist_ok=False)
    with tempfile.TemporaryDirectory(prefix="gc-journeys-") as home, Server() as server:
        root = Path(home).resolve()
        upload = root / "synthetic.txt"
        upload.write_text("test data", encoding="utf-8")
        matrix = journeys(upload)
        items = dict(core=matrix[:20], all=matrix, holdout=matrix[20:],
                     faults=defects(server.base, args.engine == "webkit"),
                     accounts=[matrix[i] for i in [0, 8, 10, 16, 17]],
                     portable=[item for item in matrix if item[0] not in {"network", "console"}])[args.set]
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            for run, workers in enumerate(args.workers):
                faults = args.set == "faults"
                result = measure(args.binary.resolve(), args.engine, args.webdriver, workers, args.count, items, run, root, server, faults, args.details)
                print(json.dumps(result), flush=True)
                bad |= bool((result["undetected"] if faults else result["failures"]) or result["order_mismatches"] or result["mixed"])
        finally:
            server.shutdown()
            thread.join()
    raise SystemExit(1 if bad else 0)


if __name__ == "__main__":
    main()
