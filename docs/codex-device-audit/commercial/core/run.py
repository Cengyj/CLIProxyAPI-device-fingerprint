"""Replay the payload experiments against the same helpers package and fixtures."""
import argparse
import base64
import gzip
import hashlib
import json
import os
import re
import subprocess
import tempfile
from pathlib import Path


def run(workspace, *args):
    result = subprocess.run(args, cwd=workspace, env={**os.environ, "GOMAXPROCS": "4"},
                            text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    if result.returncode:
        raise RuntimeError(result.stdout)
    return result.stdout


def wire_rows(workspace, binary):
    output = run(workspace, str(binary), "-test.run=^TestCommercialDevicePayloadWire$", "-test.v")
    rows = {}
    for line in output.splitlines():
        if line.startswith("WIRE "):
            row = json.loads(line[5:])
            key = (row["Case"], row["Mode"], row["Pending"])
            if key in rows:
                raise RuntimeError(f"Duplicate wire fixture {key}")
            rows[key] = (row["Errors"], base64.b64decode(row["Body"], validate=True))
    if len(rows) != 150:
        raise RuntimeError(f"Expected 150 wire fixtures, got {len(rows)}")
    return rows


def compare_wire(versions, out):
    before, after = versions["before"], versions["after"]
    if before.keys() != after.keys():
        raise RuntimeError("Different sets of wire fixtures")
    lines = ["case\tmode\tpending\tbytes\tsha256\terrors(edit,input,apply,final)"]
    for key in sorted(before):
        if before[key] != after[key]:
            raise RuntimeError(f"Changed wire bytes or error results: {key}")
        errors, body = before[key]
        lines.append("\t".join([*key, str(len(body)), hashlib.sha256(body).hexdigest(),
                                json.dumps(errors, separators=(",", ":"))]))
    data = ("\n".join(lines)+"\n").encode()
    (out / "wire.tsv.gz").write_bytes(gzip.compress(data, mtime=0))
    print(f"Matched exact bytes and four error results in {len(before)} wire fixtures.", flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("baseline", type=Path)
    parser.add_argument("candidate", type=Path)
    parser.add_argument("output", type=Path)
    parser.add_argument("--wire-only", action="store_true")
    args = parser.parse_args()
    baseline, candidate, out = (path.resolve() for path in (args.baseline, args.candidate, args.output))
    out.mkdir(parents=True, exist_ok=True)
    package = Path("internal/runtime/executor/helps")
    fixtures = ["codex_device_fingerprint_bench_test.go", "codex_device_fingerprint_review_test.go"]
    core = "codex_device_fingerprint.go"
    bench = ["-test.run=^$", "-test.bench=^BenchmarkCodexDeviceFingerprintBody$", "-test.benchmem"]
    checks = [
        "OuterMetadataValidation", "RewritesPendingDeviceField", "EscapedTargetsAndOriginalDoc",
        "EvictionHistoryRemainsBounded", "CacheBoundAndConcurrency",
        "LateSnapshotAfterCacheEviction", "VersionedClearSurvivesLateSnapshot",
        "LateVersionDoesNotReadCurrentHints",
    ]
    check_regex = "^(TestCodexDeviceFingerprint)(" + "|".join(checks) + ")$"
    sample_name = r"^BenchmarkCodexDeviceFingerprintBody/(\w+)-4\s"
    with tempfile.TemporaryDirectory() as scratch:
        tmp = Path(scratch).resolve()
        inputs, checksums, wires, saved = {}, [], {}, {"before": [], "after": []}
        for variant in saved:
            sources = fixtures if variant == "before" else fixtures + [core]
            overlay = {str(baseline/package/name): str(candidate/package/name) for name in sources}
            overlay[str(baseline/package/"codex_device_commercial_wire_test.go")] = str(
                Path(__file__).resolve().with_name("wire_test.go.in"))
            cfg = tmp / (variant + ".json")
            cfg.write_text(json.dumps({"Replace": overlay}))
            binary = tmp / (variant + ".test")
            run(baseline, "go", "test", "-mod=readonly", "-overlay", str(cfg), "-c", "-o", str(binary), "./"+str(package))
            wires[variant] = wire_rows(baseline, binary)
            if args.wire_only:
                continue
            for filename in [core] + fixtures:
                source = Path(overlay.get(str(baseline/package/filename), baseline/package/filename))
                checksums.append(f"{variant}  {hashlib.sha256(source.read_bytes()).hexdigest()}  {filename}")
            listing = run(baseline, str(binary), "-test.list=BenchmarkCodexDeviceFingerprint")
            if "BenchmarkCodexDeviceFingerprintBody" not in listing.splitlines():
                raise RuntimeError(listing)
            smoke = run(baseline, str(binary), *bench, "-test.benchtime=1x")
            inputs[variant] = re.findall(sample_name, smoke, re.M)
            result = run(baseline, str(binary), "-test.run="+check_regex, "-test.v")
            for name in checks:
                if not re.search(r"^--- PASS: TestCodexDeviceFingerprint"+name+r" \(", result, re.M):
                    raise RuntimeError(f"{variant} missing {name}")
            if "--- SKIP:" in result:
                raise RuntimeError(result)
            selected = [line.strip() for line in result.splitlines() if "--- PASS:" in line]
            (out / (variant + "-checks.txt")).write_text("\n".join(selected)+"\n")
        compare_wire(wires, out)
        if args.wire_only:
            return
        if inputs["before"] != inputs["after"] or len(inputs["after"]) != 13 or "MediumHistoryEscapedKey" not in inputs["after"]:
            raise RuntimeError(f"Fixture mismatch: {inputs}")
        print("Matched 13 body benchmarks and 8 contract tests on both binaries.", flush=True)
        for pair in range(5):
            order = ("before", "after") if pair % 2 == 0 else ("after", "before")
            for variant in order:
                result = run(baseline, str(tmp / (variant+".test")), *bench, "-test.benchtime=200ms", "-test.count=1")
                if re.findall(sample_name, result, re.M) != inputs["before"]:
                    raise RuntimeError(result)
                saved[variant].append(f"pair={pair+1} variant={variant}\n"+result)
        for variant, samples in saved.items():
            (out / (variant+".txt")).write_text("".join(samples))
        (out / "sources.txt").write_text("\n".join(checksums)+"\n")


if __name__ == "__main__":
    main()
