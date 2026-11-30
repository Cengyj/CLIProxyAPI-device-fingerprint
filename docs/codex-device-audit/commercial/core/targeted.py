"""Pair the target-bearing payload branches after warming each process."""
import argparse
import gzip
import hashlib
import json
import re
import tempfile
from datetime import datetime
from pathlib import Path

from run import run


CASES = [
    ("Rewrite", 200_000), ("Inject", 400_000),
    ("LargeHistoryRewrite", 2_500), ("LargeHistoryInject", 2_500),
]
ROW = re.compile(
    r"^BenchmarkCodexDeviceFingerprintBody/(\w+)-4\s+(\d+)\s+([\d.]+) ns/op"
    r"\s+([\d.]+) input-B\s+(\d+) B/op\s+(\d+) allocs/op$", re.M)


def now():
    return datetime.now().astimezone().isoformat(timespec="milliseconds")


def limits(source):
    start = source.index(b"// ApplyDoc is a built-in")
    return start, source.index(b"func codexDeviceDeleteAll(", start)


def build(baseline, candidate, tmp, setup):
    package = Path("internal/runtime/executor/helps")
    core = package / "codex_device_fingerprint.go"
    fixture = package / "codex_device_fingerprint_bench_test.go"
    before, after = ((d / core).read_bytes() for d in (baseline, candidate))
    bl, br = limits(before)
    cl, cr = limits(after)
    isolated = before[:bl] + after[cl:cr] + before[br:]
    if isolated == before:
        raise ValueError("Baseline and candidate have identical ApplyDoc implementations")
    setup["benchmark_sha256"] = hashlib.sha256((candidate / fixture).read_bytes()).hexdigest()
    for name, data in (("B", before), ("C", isolated)):
        left, right = limits(data)
        setup[name] = {
            "isolated_file_sha256": hashlib.sha256(data).hexdigest(),
            "ApplyDoc_sha256": hashlib.sha256(data[left:right]).hexdigest(),
        }
        generated = tmp / (name + ".go")
        generated.write_bytes(data)
        overlay = tmp / (name + ".json")
        overlay.write_text(json.dumps({"Replace": {
            str(baseline / core): str(generated), str(baseline / fixture): str(candidate / fixture),
        }}))
        binary = tmp / (name + ".test")
        run(baseline, "go", "test", "-mod=readonly", "-overlay", str(overlay),
            "-c", "-o", str(binary), "./" + str(package))
        listing = run(baseline, str(binary), "-test.list=BenchmarkCodexDeviceFingerprint").splitlines()
        if "BenchmarkCodexDeviceFingerprintBody" not in listing:
            raise RuntimeError(f"{name} is missing the body benchmark")


def observe(baseline, binary, case, iterations):
    output = run(baseline, str(binary), "-test.run=^$",
                 "-test.bench=^BenchmarkCodexDeviceFingerprintBody$/^" + case + "$",
                 "-test.benchmem", "-test.benchtime=" + str(iterations) + "x", "-test.count=2")
    hits = ROW.findall(output)
    if len(hits) != 2 or any(name != case or int(count) != iterations
                             for name, count, *_ in hits):
        raise RuntimeError(output)
    return [
        {"ns_per_op": float(ns), "input_B": int(float(size)), "B_per_op": int(memory),
         "allocs_per_op": int(allocs)}
        for _, _, ns, size, memory, allocs in hits
    ]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("baseline", type=Path)
    parser.add_argument("candidate", type=Path)
    parser.add_argument("output", type=Path, help="Output .json.gz file")
    args = parser.parse_args()
    baseline, candidate = args.baseline.resolve(), args.candidate.resolve()
    setup = {"started": now(), "go": run(baseline, "go", "version").strip()}
    samples = []
    with tempfile.TemporaryDirectory() as scratch:
        tmp = Path(scratch).resolve()
        build(baseline, candidate, tmp, setup)
        setup["timing_began"] = now()
        for pair in range(8):
            for position in range(len(CASES)):
                index = (position + pair) % len(CASES)
                case, count = CASES[index]
                order = "BC" if (pair + index) % 2 == 0 else "CB"
                for version in order:
                    start = now()
                    warm, sample = observe(baseline, tmp / (version + ".test"), case, count)
                    samples.append({
                        "pair": pair + 1, "order": order, "case": case, "version": version,
                        "iterations": count, "start": start, "end": now(),
                        "warm": warm, "sample": sample,
                    })
    data = json.dumps({"setup": setup, "samples": samples}, separators=(",", ":")) + "\n"
    args.output.parent.mkdir(parents=True, exist_ok=True)
    args.output.write_bytes(gzip.compress(data.encode(), mtime=0))
    print(f"Wrote {len(samples)} paired measurements to {args.output}")


if __name__ == "__main__":
    main()
