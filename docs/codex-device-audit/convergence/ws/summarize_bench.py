#!/usr/bin/env python3
"""Print the median of three real receiver benchmarks as a Markdown table."""
import statistics
import sys
from pathlib import Path


def samples(path):
    result = {}
    for line in path.read_text().splitlines():
        if not line.startswith("BenchmarkCodex"):
            continue
        name, iterations, *pairs = line.split()
        _, suffix = name.split("/", 1)
        key = suffix.rsplit("-", 1)[0]
        if len(pairs) % 2:
            raise ValueError(f"unpaired metric in {line}")
        metrics = {unit: float(value) for value, unit in zip(pairs[::2], pairs[1::2])}
        if "redials" in metrics:
            assert int(iterations) == 250 and metrics["redials"] == 0
            # The probe also checks all 251 creates, including warm-up.
            metrics["connections"] = metrics["redials"] + 1
            metrics["attempts"] = int(iterations) + 1
        else:
            assert int(iterations) == 200
            assert metrics["attempts"] == (400 if key.endswith("fallback") else 200)
        result.setdefault(key, []).append(metrics)
    if not result or any(len(rows) != 3 for rows in result.values()):
        raise ValueError(f"expected three trials in {path}")
    return result


baseline, candidate = (samples(Path(name)) for name in sys.argv[1:])
if baseline.keys() != candidate.keys():
    raise ValueError("benchmark names differ")
print("| 模式 / 路径 | 版本 | p50 / p95 / p99 (µs) | bytes/op | allocs/op | 上游发送 / 连接 |")
print("|---|---|---:|---:|---:|---:|")
for key in baseline:
    for label, rows in (("baseline", baseline[key]), ("candidate", candidate[key])):
        def med(metric):
            return statistics.median(row[metric] for row in rows)
        percentiles = " / ".join(f"{med(unit):.2f}" for unit in ("p50-us", "p95-us", "p99-us"))
        print(f"| {key} | {label} | {percentiles} | {med('B/op'):.0f} | {med('allocs/op'):.0f} | {med('attempts'):.0f} / {med('connections'):.0f} |")
