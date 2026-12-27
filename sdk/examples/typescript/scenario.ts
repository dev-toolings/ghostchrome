/** Drive the loopback order fixture in tools/benchmark/scenarios.py. */
import { createGhostchrome } from "../../typescript/src/index";

const url = new URL(process.argv[2] ?? "");
if (url.hostname !== "127.0.0.1" || url.protocol !== "http:" || !/^\/order-[a-z0-9-]+$/.test(url.pathname)) {
  throw new Error("Expected a loopback order fixture");
}
const gc = createGhostchrome({ command: process.env.GHOSTCHROME_BIN ?? "ghostchrome" });
try {
  const { result } = await gc.scenario({
    steps: [
      { op: "navigate", url: url.href, expect: { kind: "title", value: "Clean" } },
      { op: "click", target: "testid=pay", expect: { kind: "response", method: "POST", path: "/save", status: 201 } },
      { op: "expect", expect: { kind: "exact_text", target: "#status", value: "Saved " + url.pathname.slice(1) } },
      { op: "expect", expect: { kind: "requests", method: "POST", path: "/save", value: "1" } },
      { op: "navigate", url: url.origin + "/ledger" + url.pathname, expect: { kind: "exact_text", target: "output", value: "1" } },
    ],
  });
  console.log(JSON.stringify({ passed: result.passed, steps: result.steps.length }));
} finally {
  await gc.close();
}
