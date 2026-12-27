"""Drive the loopback order fixture in tools/benchmark/scenarios.py."""
import json
import os
from pathlib import Path
import re
import sys
from urllib.parse import urlsplit

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "python"))
from ghostchrome import Ghostchrome  # noqa: E402

url = urlsplit(sys.argv[1])
if url.hostname != "127.0.0.1" or url.scheme != "http" or not re.fullmatch(r"/order-[a-z0-9-]+", url.path):
    raise ValueError("Expected a loopback order fixture")
with Ghostchrome(command=os.environ.get("GHOSTCHROME_BIN", "ghostchrome")) as gc:
    report, _ = gc.scenario([
        {"op": "navigate", "url": url.geturl(), "expect": {"kind": "title", "value": "Clean"}},
        {"op": "click", "target": "testid=pay",
         "expect": {"kind": "response", "method": "POST", "path": "/save", "status": 201}},
        {"op": "expect", "expect": {"kind": "exact_text", "target": "#status", "value": "Saved " + url.path[1:]}},
        {"op": "expect", "expect": {"kind": "requests", "method": "POST", "path": "/save", "value": "1"}},
        {"op": "navigate", "url": f"http://{url.netloc}/ledger{url.path}",
         "expect": {"kind": "exact_text", "target": "output", "value": "1"}},
    ])
    print(json.dumps({"passed": report.passed, "steps": len(report.steps)}))
