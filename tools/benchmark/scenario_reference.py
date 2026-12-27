#!/usr/bin/env python3
"""Pair Ghostchrome and Playwright on local fixtures. No LLM, account or external site."""
import argparse
import collections
import json
import os
from pathlib import Path
import subprocess
import tempfile
import threading
import time

from scenario_mcp import isolated
from scenarios import Server, cases_for, defects, journeys, run_measured


def js(value):
    return json.dumps(str(value))


def locator(target):
    # Only the fixed corpus in scenarios.py is compiled. Never read test code
    # or locator expressions from a site, a captured trace or the command line.
    if target == 'getByRole("button", { name: "Order" })':
        return 'scope.getByRole("button", { name: "Order" })'
    if target == 'getByLabel("Note")':
        return 'scope.getByLabel("Note")'
    if target == 'getByText("Remove")':
        return 'scope.getByText("Remove")'
    if target.startswith("testid="):
        return f"scope.getByTestId({js(target[7:])})"
    if target.startswith("shadow="):
        host, child = target[7:].split(" >> ")
        return f"scope.locator({js(host)}).locator({js(child)})"
    return f"scope.locator({js(target)})"


def compile_case(case, mcp=False):
    """Emit the same actions, arming the same response and popup checks first."""
    label = case["name"].split("-")[0]
    lines = ["let scope = page", "const opener = page"]
    if mcp:
        lines.append("function verify(ok){if(!ok) throw Error('fixture assertion failed')}")
    if label in ("console", "throw"):
        lines += ["let errors = 0", "page.on('console', m=>{if(m.type()==='error')errors++})",
                  "page.on('pageerror', ()=>errors++)"]
    if label in ("network", "reject"):
        lines += ["let requests = 0", "const matches = r=>r.method()==='POST' && new URL(r.url()).pathname==='/save'",
                  "page.on('request', r=>{if(matches(r))requests++})"]
    for s in case["steps"]:
        op, target, value = s["op"], locator(s.get("target", "body")), js(s.get("value", ""))
        c = s.get("expect", {})
        kind = c.get("kind")
        if kind == "response":
            lines.append("const response = page.waitForResponse(r=>matches(r.request()))")
        if op == "click" and s["target"] == "#open":
            lines.append("const child = page.waitForEvent('popup')")
        if op == "navigate":
            lines.append("await page.goto(" + js(s["url"]) + ",{waitUntil:'domcontentloaded'})")
        elif op == "frame":
            lines.append("scope = " + target + ".contentFrame()")
        elif op == "top":
            lines.append("scope = page")
        elif op in ("opener", "popup"):
            lines.append("scope = page = " + ("opener" if op == "opener" else "await child"))
        elif op == "press":
            lines.append("await page.keyboard.press(" + value + ")")
        elif op in ("click", "hover", "fill", "select", "upload"):
            method = {"select": "selectOption", "upload": "setInputFiles"}.get(op, op)
            param = "" if op in ("click", "hover") else value
            lines.append("await " + target + "." + method + "(" + param + ")")
        elif op != "expect":
            raise ValueError(op)
        if not kind:
            continue
        el = locator(c.get("target", "body"))
        expected = js(c.get("value", ""))
        timeout = s.get("timeout_ms", 5000)
        if kind in ("response", "no_console_errors", "requests"):
            expression = {
                "response": "(await response).status()===201",
                "no_console_errors": "errors===0",
                "requests": "requests===1",
            }[kind]
            lines.append(f"verify({expression})" if mcp else f"expect({expression}).toBe(true)")
        elif mcp:
            if kind in ("text", "exact_text"):
                lines.append(f"await {el}.filter({{hasText:{expected}}}).waitFor({{state:'visible', timeout:{timeout}}})")
                if kind == "exact_text":
                    lines.append(f"verify(await {el}.innerText()==={expected})")
            elif kind in ("visible", "hidden"):
                lines.append(f"await {el}.waitFor({{state:'{kind}', timeout:{timeout}}})")
            elif kind == "enabled":
                lines.append(f"await {el}.click({{trial:true}})")
            else:
                test = {"title": f"await page.title()==={expected}", "checked": f"await {el}.isChecked()",
                        "value": f"await {el}.inputValue()==={expected}", "count": f"await {el}.count()===Number({expected})"}[kind]
                lines.append(f"verify({test})")
        else:
            if kind == "title":
                lines.append(f"await expect(page).toHaveTitle({expected})")
                continue
            if kind in ("text", "exact_text"):
                lines.append(f"await expect({el}).toBeVisible({{timeout:{timeout}}})")
            method = {"text": "toContainText", "exact_text": "toHaveText", "checked": "toBeChecked",
                      "enabled": "toBeEnabled", "visible": "toBeVisible", "hidden": "toBeHidden",
                      "value": "toHaveValue", "count": "toHaveCount"}[kind]
            param = "" if "value" not in c else (str(int(c["value"])) if kind == "count" else expected) + ","
            lines.append(f"await expect({el}).{method}({param}{{timeout:{timeout},useInnerText:true}})")
    return ";\n".join(lines)


def pw_code(case):
    # The official MCP exposes one script tool. Each call creates and closes
    # its own context. Never evaluate code supplied by the page.
    return ("async source=>{const ctx=await source.context().browser().newContext();try{"
            "let page=await ctx.newPage();page.setDefaultTimeout(5000);" + compile_case(case, True) +
            ";return 'fixture_verified'}finally{await ctx.close()}}")


def assess(server, wanted):
    with server.lock:
        actual, mixed = server.orders.copy(), server.mixed
        server.orders.clear()
        server.mixed = 0
    return {"mixed": mixed, "orders": sum(actual.values()),
            "order_mismatches": len(actual-wanted) + len(wanted-actual)}


def run_mcp(args, server, matrix, root, output):
    cmd = ["bun", args.modules / "@playwright/mcp/cli.js", "--isolated", "--headless",
           "--executable-path", args.chrome, "--caps", "testing"]
    errors = 0
    with isolated([args.mcp], root) as gc, isolated(cmd, root) as pw:
        for name, client in [("ghostchrome", gc), ("playwright", pw)]:
            tools = client.get(client.send("tools/list", {}))["result"]["tools"]
            catalog = dict(driver=name, tool_count=len(tools), catalog_bytes=wire(tools))
            if args.tokenizer:
                catalog["catalog_tokens"] = token_counts(args.tokenizer, [tools])[0]
            print(json.dumps(catalog), flush=True)
        for i in range(args.rounds):
            rows = []
            messages = []
            for j, _ in enumerate(matrix):
                for name, client in pair(i + j, gc, pw):
                    wanted = collections.Counter()
                    case = cases_for(server, matrix, f"{i}-{name}", j, 1, wanted)[0]
                    if name == "ghostchrome":
                        tool, params = "scenario", {"steps": case["steps"]}
                    else:
                        tool, params = "browser_run_code_unsafe", {"code": pw_code(case)}
                    start = time.monotonic()
                    reply = client.get(client.call(tool, **params), timeout=45)
                    ms = round((time.monotonic()-start)*1000, 3)
                    result = reply.get("result", {})
                    text = result.get("content", [{}])[0].get("text", "")
                    ok = "error" not in reply and not result.get("isError")
                    if ok:
                        if name == "ghostchrome":
                            ok = bool(json.loads(text)["passed"])
                        else:
                            ok = "fixture_verified" in text.split("### Ran Playwright code")[0]
                    oracle = assess(server, wanted)
                    row = dict(driver=name, run=i, journey=matrix[j][0], ms=ms, ok=ok,
                               input_bytes=wire(dict(name=tool, arguments=params)), output_bytes=wire(result),
                               calls=1, **oracle)
                    rows.append(row)
                    messages.extend([dict(name=tool, arguments=params), result])
                    errors += int(not ok or oracle["mixed"] or oracle["order_mismatches"])
            if args.tokenizer:
                sizes = token_counts(args.tokenizer, messages)
                for n, row in enumerate(rows):
                    row.update(input_tokens=sizes[2*n], output_tokens=sizes[2*n+1])
            for row in rows:
                print(json.dumps(row), file=output, flush=True)
            print(json.dumps({"round": i, "pairs": len(matrix), "failed": [
                (r["driver"], r["journey"]) for r in rows if not r["ok"] or r["mixed"] or r["order_mismatches"]]}), flush=True)
    return errors


def wire(value):
    return len(json.dumps(value, separators=(",", ":"), ensure_ascii=False).encode())


def token_counts(directory, messages):
    """Offline counts of canonical tool payloads only. No model or billing claims."""
    script = """import {encode} from 'gpt-tokenizer/encoding/o200k_base'
const messages = JSON.parse(await Bun.stdin.text())
console.log(JSON.stringify(messages.map(message=>encode(message).length)))"""
    encoded = [json.dumps(msg, separators=(",", ":"), ensure_ascii=False) for msg in messages]
    sizes = json.loads(subprocess.check_output(
        ["bun", "--no-install", "-e", script], cwd=directory, env=dict(PATH=os.environ["PATH"]),
        input=json.dumps(encoded), text=True, timeout=30))
    assert len(sizes) == len(messages)
    return sizes


def pair(i, gc, pw):
    ordered = [("ghostchrome", gc), ("playwright", pw)]
    return ordered[::-1] if i % 2 else ordered


def playwright_test(args, root, env, cases):
    package = args.modules / "@playwright/test"
    spec = root / "orders.spec.cjs"
    spec.write_text("const {test, expect} = require(" + js(package / "index.js") + ")\n" +
                    "\n".join("test(" + js(c["name"]) + ", async ({page})=>{\n" +
                              compile_case(c) + "\n})" for c in cases), encoding="utf-8")
    config = root / "playwright.config.cjs"
    config.write_text("module.exports=" + json.dumps(dict(
        testDir=".", workers=1, retries=0, timeout=30000, reporter="json",
        use={"browserName": "chromium", "headless": True, "launchOptions": {"executablePath": str(args.chrome)}})),
        encoding="utf-8")
    cmd = ["bun", package / "cli.js", "test", "--config", config]
    rc, raw, wall, peaks = run_measured(cmd, "", root, env)
    data = json.loads(raw)
    if data["errors"]:
        raise RuntimeError("Playwright Test configuration or runtime error")
    results = []
    for suite in data["suites"]:
        for entry in suite["specs"]:
            runs = entry["tests"][0]["results"]
            assert len(runs) == 1
            r = runs[0]
            results.append((entry["title"], r["status"] == "passed", r["duration"], r["status"]))
    assert len(results) == len(cases) and (rc == 0) == all(r[1] for r in results)
    return results, wall, peaks


def ghostchrome_test(args, root, env, cases):
    rc, raw, wall, peaks = run_measured([args.binary, "test", "-", "--workers", "1", "--json"],
                                       json.dumps(cases), root, env)
    data = json.loads(raw)
    assert (rc == 0) == (data["failed"] == 0)
    return [(r["name"], r["passed"], r["duration_ms"], r.get("code")) for r in data["results"]], wall, peaks


def run_tests(args, server, matrix, root, output):
    env = dict(PATH=os.environ["PATH"], HOME=str(root), TMPDIR=str(root) + "/", GHOSTCHROME_NO_DAEMON="1",
               PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD="1", CI="1")
    errors = 0
    bad = defects(server.base) if args.defects else []
    matrix = matrix + bad
    for i in range(args.rounds):
        for name, runner in pair(i, ghostchrome_test, playwright_test):
            wanted = collections.Counter()
            cases = cases_for(server, matrix, f"{i}-{name}", 0, len(matrix), wanted)
            results, wall, peaks = runner(args, root, env, cases)
            assert [r[0] for r in results] == [c["name"] for c in cases]
            expected = dict(bad)
            problems = []
            for ident, passed, ms, status in results:
                label = ident.split("-")[0]
                ok = passed == (label not in expected)
                if not ok:
                    problems.append(label)
                print(json.dumps(dict(driver=name, run=i, journey=label, passed=passed, status=status,
                                      ms=ms, correct=ok)), file=output, flush=True)
            oracle = assess(server, wanted)
            row = dict(driver=name, run=i, cases=len(results), seconds=round(wall, 3), peaks=peaks,
                       wrong_verdicts=problems, **oracle)
            print(json.dumps(row), flush=True)
            errors += int(bool(problems or oracle["mixed"] or oracle["order_mismatches"]))
    return errors


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", type=Path, required=True)
    parser.add_argument("--mcp", type=Path, required=True)
    parser.add_argument("--modules", type=Path, required=True)
    parser.add_argument("--chrome", type=Path, required=True)
    parser.add_argument("--details", type=Path, required=True)
    parser.add_argument("--rounds", type=int, default=1)
    parser.add_argument("--tokenizer", type=Path, help="Local Bun directory with gpt-tokenizer for offline o200k_base MCP counts")
    parser.add_argument("--mode", choices=["mcp", "test"], required=True)
    parser.add_argument("--defects", action="store_true", help="Include seven deliberate defects in the test pairs")
    args = parser.parse_args()
    if not 1 <= args.rounds <= 100 or args.defects and args.mode != "test":
        parser.error("use 1 to 100 rounds and inject defects only in test mode")
    args.binary, args.mcp = args.binary.resolve(), args.mcp.resolve()
    args.chrome, args.modules = args.chrome.resolve(), args.modules.resolve()
    with Server() as server, tempfile.TemporaryDirectory(prefix="gc-test-pairs-") as home, \
            args.details.open("x", encoding="utf-8") as output:
        root = Path(home).resolve()
        upload = root / "synthetic.txt"
        upload.write_text("test data", encoding="utf-8")
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            run = run_mcp if args.mode == "mcp" else run_tests
            errors = run(args, server, journeys(upload), root, output)
        finally:
            server.shutdown()
            thread.join()
    raise SystemExit(1 if errors else 0)


if __name__ == "__main__":
    main()
