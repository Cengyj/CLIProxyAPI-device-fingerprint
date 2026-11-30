"""Repeat six paired loads, or validate and summarize recorded runs."""
import argparse
import itertools
import json
import os
from pathlib import Path
import statistics
import subprocess

RUN = Path(__file__).resolve().parents[1] / "service" / "run.sh"
MODES = ("off", "device", "inject")
WAVES = (64,) + (128,) * 16
LANES = 4


def rows(path):
    return [json.loads(line) for line in path.read_text().splitlines()]


def percentile(ordered, pct):
    return ordered[(len(ordered) * pct + 99) // 100 - 1]


def run_pair(out, sources, modes, pair):
    versions = "BC" if pair % 2 else "CB"
    for version in versions:
        dest = out / f"{pair}-{version}"
        env = {**os.environ, "CPA_AUDIT_WS_MODES": ",".join(modes), "CPA_AUDIT_WS_HEAP": "1" if pair == 1 else "0"}
        subprocess.run(["sh", str(RUN), str(sources[version]), str(dest), "wstail"], env=env, check=True)


def check_run(dest, modes):
    frames = rows(dest / "ws-load.jsonl")
    windows = rows(dest / "ws-windows.jsonl")
    closes = rows(dest / "ws-close.jsonl")
    expected_slots = [(m, i) for m in modes for i in range(len(WAVES))]
    for seq in (frames, windows):
        if [(s["mode"], s["wave"]) for s in seq] != expected_slots:
            raise ValueError(f"incomplete mode or wave in {dest}")
    if [(r["mode"], r["established_before_close"], r["established_after_close"]) for r in closes] != [
        (mode, LANES, 0) for mode in modes
    ]:
        raise ValueError(f"socket cleanup differs in {dest}")
    if (dest / "test.log").read_text().splitlines()[-1] != "PASS":
        raise ValueError(f"probe did not pass in {dest}")
    forwarded = 0
    session_counts = {}
    marker = b"codex websockets: request forwarded session="
    with (dest / "server.log").open("rb") as log:
        for line in log:
            if marker in line:
                session = line.split(marker, 1)[1].split(b" ", 1)[0]
                session_counts[session] = session_counts.get(session, 0) + 1
                forwarded += 1
    if len(session_counts) != LANES * len(modes) or set(session_counts.values()) != {2 * sum(WAVES)}:
        raise ValueError(f"incorrect duplex forwarding count in {dest}")
    if forwarded != sum(r["upstream_frames"] for r in frames):
        raise ValueError(f"probe and service counters differ in {dest}")
    results = {}
    for mode in modes:
        timings = []
        elapsed = cpu_us = throttled_us = 0
        pressure_us = []
        rss, goroutines = [], set()
        for frame, window in zip(frames, windows):
            if frame["mode"] != mode:
                continue
            i = frame["wave"]
            ns = frame["exchange_ns"]
            offsets = window["exchange_start_ns"]
            count = LANES * WAVES[i]
            duration = frame["elapsed_ns"]
            if (len(ns) != count or len(offsets) != count or duration != window["elapsed_ns"]
                    or min(ns) <= 0 or min(offsets) < 0 or frame["handshakes_total"] != LANES
                    or frame["upstream_frames"] != 2 * count):
                raise ValueError(f"invalid timing or upstream counters in {dest}/{mode}/{i}")
            for j in range(count):
                end = offsets[j] + ns[j]
                if end > duration or (j % WAVES[i] != WAVES[i] - 1 and end > offsets[j + 1]):
                    raise ValueError(f"invalid lane timeline in {dest}/{mode}/{i}")
            rss.append(int(frame["resources"]["rss_KiB"]))
            goroutines.add(frame["resources"]["goroutines"])
            if i == 0:
                continue
            timings.extend(ns)
            elapsed += duration
            cpu_us += window["cgroup_cpu"]["usage_usec"]
            throttled_us += window["cgroup_cpu"]["throttled_usec"]
            pressure = window["cpu_pressure_us"]
            if pressure is not None and "some" in pressure:
                pressure_us.append(pressure["some"])
        ordered = sorted(timings)
        results[mode] = {
            "exchanges": len(ordered), "frames_per_s": len(ordered) * 2e9 / elapsed,
            "latency_ms": [percentile(ordered, pct) / 1e6 for pct in (50, 95, 99)],
            "rss_kib": [min(rss), max(rss)], "goroutines": sorted(goroutines),
            "cpu_cores": cpu_us * 1000 / elapsed, "quota_throttle_us": throttled_us,
            "cpu_some_us": sum(pressure_us) if len(pressure_us) == len(WAVES) - 1 else None,
        }
    return results


def summarize(root, historical):
    modes = ("inject",) if historical else MODES
    series = {"B": [], "C": []}
    builds = {}
    for pair, order in enumerate(itertools.permutations(MODES), start=1):
        for version in series:
            dest = root / f"{pair}-{version}"
            build = (dest / "build.sha256").read_text().splitlines()
            if builds.setdefault(version, build) != build:
                raise ValueError(f"server or probe changed in {dest}")
            series[version].append(check_run(dest, modes if historical else order))
    if builds["B"][1:] != builds["C"][1:]:
        raise ValueError("build toolchain, probe or userspace differs")
    result = {}
    for mode in modes:
        before = [trial[mode] for trial in series["B"]]
        after = [trial[mode] for trial in series["C"]]
        shifts = [r["latency_ms"][2] - l["latency_ms"][2] for l, r in zip(before, after)]
        result[mode] = {
            "runs": {"B": before, "C": after},
            "paired_p99_delta_ms": shifts, "median_paired_p99_delta_ms": statistics.median(shifts),
        }
    return {"builds": builds, "modes": result}


if __name__ == "__main__":
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("output", type=Path)
    p.add_argument("--baseline", type=Path)
    p.add_argument("--candidate", type=Path)
    p.add_argument("--historical", action="store_true", help="only run the prior round's inject case")
    args = p.parse_args()
    if bool(args.baseline) != bool(args.candidate):
        p.error("provide both trees to deploy, or neither to read existing runs")
    if args.baseline:
        args.output.mkdir(parents=True, exist_ok=False)
        sources = {"B": args.baseline.resolve(), "C": args.candidate.resolve()}
        for n, order in enumerate(itertools.permutations(MODES), start=1):
            run_pair(args.output, sources, ("inject",) if args.historical else order, n)
    print(json.dumps(summarize(args.output, args.historical), indent=2))
