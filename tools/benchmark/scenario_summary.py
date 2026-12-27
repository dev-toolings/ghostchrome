#!/usr/bin/env python3
"""Pair scenario_reference.py results by fixture and run. Reject incomplete comparisons."""
import argparse
import collections
import json
import math
from pathlib import Path
import random
import statistics

DRIVERS = ("ghostchrome", "playwright")


def percentile(series, probability):
    return sorted(series)[math.ceil(len(series) * probability) - 1]


def paired(a, b):
    """Mean reduction relative to the reference, resampling whole paired rounds."""
    if len(a) != len(b) or not a or min(b) <= 0:
        raise ValueError("unpaired or missing reference measurements")
    rng = random.Random(42)
    deltas = []
    for _ in range(5000):
        indices = rng.choices(range(len(a)), k=len(a))
        deltas.append(100 * (1 - sum(a[i] for i in indices) / sum(b[i] for i in indices)))
    return dict(reduction_percent=round(100 * (1 - sum(a) / sum(b)), 3),
                paired_bootstrap_95=[round(percentile(deltas, p), 3) for p in (0.025, 0.975)])


def values(rows, field):
    return [r[field] for r in rows]


def summarize(rows, logs, mode, rounds):
    grouped = collections.defaultdict(dict)
    for row in rows:
        key = (row["driver"], row["run"])
        if row["journey"] in grouped[key]:
            raise ValueError("duplicate journey")
        grouped[key][row["journey"]] = row
    if set(grouped) != {(name, i) for name in DRIVERS for i in range(rounds)}:
        raise ValueError("missing or unexpected round")
    names = list(grouped[DRIVERS[0], 0])
    if len(names) not in ([30] if mode == "mcp" else [30, 37]) or any(set(g) != set(names) for g in grouped.values()):
        raise ValueError("journey sets differ or are incomplete")
    main = {}
    per_case = {}
    comparisons = collections.defaultdict(list)
    for driver in DRIVERS:
        by_run = [[grouped[driver, i][key] for key in names] for i in range(rounds)]
        data = [r for batch in by_run for r in batch]
        entries = [r for r in logs if r.get("driver") == driver]
        table = {}
        for label in names:
            subset = [grouped[driver, i][label] for i in range(rounds)]
            key = "correct" if mode == "test" else "ok"
            ms = values(subset, "ms")
            row = dict(n=len(subset), correct=sum(values(subset, key)),
                       median_ms=statistics.median(ms), p95_ms=percentile(ms, .95))
            if mode == "mcp" and "input_tokens" in data[0]:
                row["tokens"] = sum(r["input_tokens"] + r["output_tokens"] for r in subset)
            table[label] = row
        per_case[driver] = table
        overview = dict(cases=len(data), correct=sum(r["correct"] for r in table.values()),
                        last_ten_correct=sum(table[k]["correct"] for k in names[20:30]))
        if mode == "test":
            batches = sorted(entries, key=lambda x: x["run"])
            if values(batches, "run") != list(range(rounds)) or any(r["cases"] != len(names) for r in batches):
                raise ValueError("missing process measurements")
            overview.update(positive_passes=sum(r["passed"] for r in data if r["journey"] in names[:30]),
                            injected_rejected=sum(not r["passed"] for r in data if r["journey"] in names[30:]),
                            wrong_rounds=sum(bool(b["wrong_verdicts"]) for b in batches))
            series = dict(seconds=values(batches, "seconds"),
                          peak_tree_mib=[r["peaks"]["tree_kib"] / 1024 for r in batches],
                          peak_driver_mib=[r["peaks"]["driver_kib"] / 1024 for r in batches])
            oracle = batches
        else:
            ms = values(data, "ms")
            overview.update(median_ms=statistics.median(ms), p95_ms=percentile(ms, .95),
                            calls=sum(values(data, "calls")), total_ms=round(sum(ms), 3))
            series = dict(seconds=[sum(values(group, "ms")) / 1000 for group in by_run])
            if "input_tokens" in data[0]:
                if len(entries) != 1:
                    raise ValueError("expected one measured catalog per driver")
                catalog = entries[0]["catalog_tokens"]
                tokens = [sum(r["input_tokens"] + r["output_tokens"] for r in group) for group in by_run]
                successes = overview["correct"]
                overview.update(catalog_tokens=catalog, tool_count=entries[0]["tool_count"],
                                input_tokens=sum(values(data, "input_tokens")), output_tokens=sum(values(data, "output_tokens")),
                                per_success=round(sum(tokens) / successes, 3) if successes else None,
                                per_success_one_catalog=round((sum(tokens) + catalog) / successes, 3) if successes else None)
                series.update(tokens=tokens, tokens_one_catalog=[n + catalog / rounds for n in tokens],
                              tokens_catalog_each_round=[n + catalog for n in tokens])
            oracle = data
        for key in ("mixed", "order_mismatches", "orders"):
            overview[key] = sum(values(oracle, key))
        for key, seq in series.items():
            comparisons[key].append(seq)
            overview[key] = dict(mean=round(statistics.mean(seq), 3), median=round(statistics.median(seq), 3),
                                 p95=round(percentile(seq, .95), 3), peak=round(max(seq), 3))
        main[driver] = overview
    complete = all(r["correct"] == r["cases"] and not r["mixed"] and not r["order_mismatches"]
                   and not r.get("wrong_rounds") for r in main.values())
    return dict(mode=mode, rounds=rounds, complete=complete, drivers=main,
                paired={key: paired(*seq) for key, seq in comparisons.items()}, journeys=per_case)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--mode", choices=["mcp", "test"], required=True)
    parser.add_argument("--details", type=Path, required=True)
    parser.add_argument("--log", type=Path, required=True, help="Captured stdout from scenario_reference.py")
    parser.add_argument("--rounds", type=int, required=True)
    args = parser.parse_args()
    rows = [json.loads(line) for line in args.details.read_text().splitlines()]
    logs = [json.loads(line) for line in args.log.read_text().splitlines() if line.startswith("{")]
    report = summarize(rows, logs, args.mode, args.rounds)
    print(json.dumps(report, indent=2))
    raise SystemExit(0 if report["complete"] else 1)


if __name__ == "__main__":
    main()
