"""Replay credential persistence samples from two local CPA source trees."""
import argparse
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile

parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument("baseline", type=Path)
parser.add_argument("output", type=Path, help="new directory for the raw local test output")
parser.add_argument("--bench", action="store_true", help="also run five paired save benchmarks")
args = parser.parse_args()
here = Path(__file__).resolve().parent
candidate = here.parents[3]
baseline = args.baseline.resolve()
output = args.output.resolve()
output.mkdir(parents=True, exist_ok=False)
fixture = Path("internal/runtime/executor/codex_device_fingerprint_legacy_save_test.go")
bench = Path("internal/auth/codex/codex_device_fingerprint_typed_save_bench_test.go")
selector = "TestCodexDeviceFingerprintLegacySaveAndModeSwitch"
benchmark = "BenchmarkCodexDeviceFingerprintTypedConfigurationSave"

with tempfile.TemporaryDirectory() as scratch:
    tmp = Path(scratch)
    for label, source in (("before", baseline), ("after", candidate)):
        mapping = {str(source / bench): str(here / "typed_save_bench_test.go.txt")}
        if label == "before":
            mapping[str(source / fixture)] = str(candidate / fixture)
        overlay = tmp / (label + ".json")
        overlay.write_text(json.dumps({"Replace": mapping}))
        flags = ["-mod=readonly", "-overlay", str(overlay)]
        with (output / (label + "-wire.jsonl")).open("w") as log:
            wire = subprocess.run(
                ["go", "test", *flags, "-json", "-count=1", "./internal/runtime/executor", "-run", "^" + selector + "$"],
                cwd=source, stdout=log, check=False,
            )
        rows = [json.loads(line) for line in (output / (label + "-wire.jsonl")).read_text().splitlines()]
        tests = [row for row in rows if "/" in row.get("Test", "") and row["Action"] in ("pass", "fail", "skip")]
        failures = [row["Test"].split("/")[-1] for row in tests if row["Action"] == "fail"]
        print(label, "cases", len(tests), "failures", failures, flush=True)
        if not tests or (label == "after" and wire.returncode):
            raise SystemExit(f"inspect {label}-wire.jsonl")
        if not args.bench:
            continue
        executable = tmp / (label + ".test")
        subprocess.run(["go", "test", *flags, "-c", "-o", str(executable), "./internal/auth/codex"], cwd=source, check=True)
        names = subprocess.check_output([str(executable), "-test.list=^" + benchmark + "$"], cwd=source, text=True)
        if benchmark not in names.splitlines():
            raise SystemExit("benchmark missing")

    if not args.bench:
        raise SystemExit(0)
    env = dict(os.environ, GOMAXPROCS="2")
    timing = []
    for pair in range(1, 6):
        order = ("before", "after") if pair % 2 else ("after", "before")
        for label in order:
            raw = subprocess.check_output(
                [str(tmp / (label + ".test")), "-test.run=^$", "-test.bench=^" + benchmark + "$",
                 "-test.benchtime=50x", "-test.benchmem", "-test.count=1"], cwd=tmp, env=env, text=True,
            )
            (output / f"bench-{pair}-{label}.txt").write_text(raw)
            sample = re.search(r"^\s*50\s+([0-9.]+) ns/op\s+([0-9.]+) B/op\s+([0-9.]+) allocs/op", raw, re.M)
            if not sample:
                raise SystemExit(f"missing benchmark measurements for {label} in pair {pair}")
            ns, memory, allocs = map(float, sample.groups())
            timing.append(dict(pair=pair, version=label, ns_per_op=ns, B_per_op=memory, allocs_per_op=allocs))
    (output / "benchmarks.json").write_text(json.dumps(timing, indent=2) + "\n")
