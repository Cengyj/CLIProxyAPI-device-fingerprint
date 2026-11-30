"""Replay paired WS service trials, or summarize the archived measurements."""
import argparse
import hashlib
from itertools import permutations
import json
import os
from pathlib import Path
from statistics import median
import subprocess

RUN = Path(__file__).resolve().parent.parent / "service" / "run.sh"
MODES = ("off", "device", "inject")
LANES = 4
WAVE_EXCHANGES = [LANES * n for n in (8, 64, 64, 64, 64)]
FRAMES_PER_TRIAL = len(MODES) * 2 * sum(WAVE_EXCHANGES)


def read_rows(file):
    return [json.loads(line) for line in file.read_text().splitlines()]


def quantile(values, percentile):
    return values[(len(values) * percentile + 99) // 100 - 1]


def read_trial(run, order):
    rows = read_rows(run / "ws-load.jsonl")
    waves = [(mode, wave) for mode in order for wave in range(len(WAVE_EXCHANGES))]
    if [(r["mode"], r["wave"]) for r in rows] != waves:
        raise ValueError(f"incomplete mode/wave sequence in {run}")
    closed = read_rows(run / "ws-close.jsonl")
    sockets = [(r["mode"], r["established_before_close"], r["established_after_close"]) for r in closed]
    if sockets != [(mode, LANES, 0) for mode in order]:
        raise ValueError(f"upstream socket cleanup failed in {run}")

    results = {}
    for mode in order:
        data = [row for row in rows if row["mode"] == mode]
        for wave, expected in zip(data, WAVE_EXCHANGES):
            samples = wave["exchange_ns"]
            if len(samples) != expected or min(samples) <= 0 or wave["elapsed_ns"] <= 0:
                raise ValueError(f"incomplete timings in {run}/{mode}")
            if wave["handshakes_total"] != LANES or wave["upstream_frames"] != 2 * expected:
                raise ValueError(f"unexpected handshakes or tool exchanges in {run}/{mode}")
        measured = data[1:]  # The first wave opens the sockets and warms the service.
        ns = sorted(value for wave in measured for value in wave["exchange_ns"])
        duration = sum(wave["elapsed_ns"] for wave in measured)
        results[mode] = {
            "frames": 2 * len(ns),
            "frames_per_second": 2 * len(ns) * 1e9 / duration,
            "latency_ms": [quantile(ns, p) / 1e6 for p in (50, 95, 99)],
            "goroutines": [wave["resources"]["goroutines"] for wave in data],
            "rss_kib": [int(wave["resources"]["rss_KiB"]) for wave in data],
            "server_cpu_ticks": data[-1]["cpu_ticks"] - data[0]["cpu_ticks"],
            "throttled_usec": data[-1]["cgroup_cpu"]["throttled_usec"] - data[0]["cgroup_cpu"]["throttled_usec"],
        }
    return results


def execute(out, baseline, candidate, candidate_first):
    out.mkdir(parents=True, exist_ok=False)
    trees = {"B": baseline.resolve(), "C": candidate.resolve()}
    for pair, order in enumerate(permutations(MODES), 1):
        versions = "BC" if pair % 2 else "CB"
        if candidate_first:
            versions = versions[::-1]
        for version in versions:
            run = out / f"{pair}-{version}"
            env = {**os.environ, "CPA_AUDIT_WS_MODES": ",".join(order), "CPA_AUDIT_WS_HEAP": "1" if pair == 1 else "0"}
            subprocess.run(["sh", str(RUN), str(trees[version]), str(run), "wsload"], check=True, env=env)
            # These records come from streamCodexDuplex. The upstream receiver
            # also checks the actual frames, tool references and socket ownership.
            log = (run / "server.log").read_bytes()
            forwarded = sum(b"codex websockets: request forwarded session=" in line for line in log.splitlines())
            if forwarded != FRAMES_PER_TRIAL:
                raise ValueError(f"unexpected duplex path count {forwarded} in {run}")
            path = {"forwarded": forwarded, "log_sha256": hashlib.sha256(log).hexdigest()}
            (run / "path.json").write_text(json.dumps(path) + "\n")
            read_trial(run, order)


def describe(trials):
    return {
        "frames": sum(trial["frames"] for trial in trials),
        "median_frames_per_second": median(trial["frames_per_second"] for trial in trials),
        "median_latency_ms": [median(trial["latency_ms"][i] for trial in trials) for i in range(3)],
        "rss_kib": [
            min(min(trial["rss_kib"]) for trial in trials),
            max(max(trial["rss_kib"]) for trial in trials),
        ],
        "goroutines": sorted({n for trial in trials for n in trial["goroutines"]}),
        "server_cpu_ticks": sum(trial["server_cpu_ticks"] for trial in trials),
        "throttled_usec": sum(trial["throttled_usec"] for trial in trials),
    }


def summarize(out):
    trials = {"B": [], "C": []}
    builds = {}
    for pair, order in enumerate(permutations(MODES), 1):
        for version in trials:
            run = out / f"{pair}-{version}"
            build = (run / "build.sha256").read_text().splitlines()
            if builds.setdefault(version, build) != build:
                raise ValueError(f"build changed in {run}")
            forward = json.loads((run / "path.json").read_text())
            log = (run / "server.log").read_bytes()
            if forward["log_sha256"] != hashlib.sha256(log).hexdigest():
                raise ValueError(f"service log checksum failed in {run}")
            observed = sum(b"codex websockets: request forwarded session=" in line for line in log.splitlines())
            if observed != FRAMES_PER_TRIAL or observed != forward["forwarded"]:
                raise ValueError(f"missing duplex confirmation in {run}")
            trials[version].append(read_trial(run, order))
    if builds["B"][1:] != builds["C"][1:]:
        raise ValueError("probe, image or toolchain differs between versions")
    for mode in MODES:
        before = [trial[mode] for trial in trials["B"]]
        after = [trial[mode] for trial in trials["C"]]
        changes = [
            100 * (c["frames_per_second"] / b["frames_per_second"] - 1)
            for b, c in zip(before, after)
        ]
        yield {
            "mode": mode, "B": describe(before), "C": describe(after),
            "paired_rps_pct": changes, "median_paired_rps_pct": median(changes),
        }


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("output", type=Path)
    parser.add_argument("--baseline", type=Path)
    parser.add_argument("--candidate", type=Path)
    parser.add_argument("--candidate-first", action="store_true", help="reverse the version order in every pair")
    args = parser.parse_args()
    if bool(args.baseline) != bool(args.candidate):
        parser.error("provide both source trees, or neither to summarize existing evidence")
    if args.baseline:
        execute(args.output, args.baseline, args.candidate, args.candidate_first)
    print(json.dumps(list(summarize(args.output)), indent=2))
