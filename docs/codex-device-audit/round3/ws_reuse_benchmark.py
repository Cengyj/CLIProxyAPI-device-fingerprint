"""Run 12 sequential B/C pairs of real-loopback WS reuse per mode."""
import argparse
import ctypes
import ctypes.util
import datetime
import gzip
import hashlib
import json
import os
from pathlib import Path
import platform
import re
import subprocess
import tempfile
import time


BENCH = "BenchmarkCodexDeviceFingerprintWebsocketReuse"
PACKAGE = "./internal/runtime/executor"
FIXTURE = "internal/runtime/executor/codex_device_fingerprint_websocket_bench_test.go"
ORDER = [
    ("off", "device", "inject"), ("device", "inject", "off"), ("inject", "off", "device"),
    ("inject", "device", "off"), ("device", "off", "inject"), ("off", "inject", "device"),
]
ENV = {**os.environ, "GOMAXPROCS": "2"}


def sha(path):
    digest = hashlib.sha256()
    with path.open("rb") as f:
        for block in iter(lambda: f.read(1024 * 1024), b""):
            digest.update(block)
    return digest.hexdigest()


def cpu_ticks():
    """Mach HOST_CPU_LOAD_INFO aggregates user, system, idle, nice across cores."""
    if platform.system() != "Darwin":
        return None
    system = ctypes.CDLL(ctypes.util.find_library("System"))
    host = system.mach_host_self()

    def read():
        ticks = (ctypes.c_uint32 * 4)()
        count = ctypes.c_uint32(4)
        if system.host_statistics(host, 3, ctypes.byref(ticks), ctypes.byref(count)) != 0 or count.value != 4:
            raise RuntimeError("HOST_CPU_LOAD_INFO unavailable")
        return list(ticks)

    return read


def stamp():
    return datetime.datetime.now().astimezone().isoformat(timespec="microseconds")


def sample(exe, mode, cwd, ticker):
    # Go invokes the same benchmark twice in this process. Retain both outputs.
    # The first 2,000 round trips warm this executable and mode.
    args = [str(exe), "-test.run", "^$", "-test.bench", f"^{BENCH}$/^{mode}$",
            "-test.benchtime=2000x", "-test.benchmem", "-test.count=2"]
    began = stamp()
    cpu_before = ticker() if ticker else None
    load_before = os.getloadavg()
    with tempfile.TemporaryFile(mode="w+") as output:
        start = time.monotonic()
        proc = subprocess.Popen(args, cwd=cwd, env=ENV, stdout=output, stderr=subprocess.STDOUT)
        _, status, usage = os.wait4(proc.pid, 0)
        proc.returncode = os.waitstatus_to_exitcode(status)
        wall = time.monotonic() - start
        cpu_after = ticker() if ticker else None
        output.seek(0)
        raw = output.read()
    if proc.returncode != 0:
        raise RuntimeError(raw)
    pattern = rf"{BENCH}/{mode}-2\s+2000\s+([\d.]+) ns/op\s+0 redials\s+(\d+) B/op\s+(\d+) allocs/op"
    measurements = [{"ns_per_op":float(ns), "bytes_per_op":int(b), "allocs_per_op":int(a), "redials":0}
                    for ns, b, a in re.findall(pattern,raw)]
    if len(measurements) != 2 or not raw.rstrip().endswith("PASS"):
        raise ValueError(f"Expected one warmup and one measured pass for {mode}: {raw}")
    busy_pct = None
    if ticker:
        weights = [(a - b) % (2**32) for a, b in zip(cpu_after, cpu_before)]
        if sum(weights):
            busy_pct = 100 * (sum(weights) - weights[2]) / sum(weights)
    return {
        "began":began, "ended":stamp(), "warmup":measurements[0], "measured":measurements[1],
        "process_wall_seconds":wall, "user_seconds":usage.ru_utime, "system_seconds":usage.ru_stime,
        "voluntary_context_switches":usage.ru_nvcsw, "involuntary_context_switches":usage.ru_nivcsw,
        "host_busy_percent":busy_pct, "loadavg_before":load_before, "loadavg_after":os.getloadavg(),
        "raw":raw,
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--baseline", required=True, type=Path)
    parser.add_argument("--candidate", required=True, type=Path)
    parser.add_argument("--output", required=True, type=Path, help="new .json.gz archive")
    args = parser.parse_args()
    if args.output.exists():
        parser.error("--output must name a new archive")
    result = {
        "toolchain":subprocess.check_output(["go","version"],text=True).strip(),
        "os":platform.platform(), "logical_cpus":os.cpu_count(), "gomaxprocs":2,
        "pairs_per_mode":12, "round_trips_per_sample":2000,
        "host_busy_definition":"Mach user+system+nice ticks / total across logical CPUs over complete child process; null on other platforms.",
        "resource_scope":"Each process includes startup, the discarded first 2000x and the measured second 2000x. The simulated peer executes in the same process.",
        "builds":{}, "samples":[],
    }
    ticker = cpu_ticks()
    with tempfile.TemporaryDirectory(prefix="cpa-ws-reuse-") as temp:
        cwd = Path(temp)
        for label, root in (("B",args.baseline),("C",args.candidate)):
            exe=cwd/(label+".test")
            subprocess.run(["go","test","-c","-mod=readonly","-o",str(exe),PACKAGE],
                           cwd=root,env=ENV,check=True)
            listed=subprocess.check_output([str(exe),"-test.list",f"^{BENCH}$"],cwd=cwd,env=ENV,text=True).strip()
            if listed != BENCH:
                raise ValueError(f"Unexpected benchmark list: {listed}")
            result["builds"][label]={"test_binary_sha256":sha(exe),"fixture_sha256":sha(root/FIXTURE)}
        if result["builds"]["B"]["fixture_sha256"] != result["builds"]["C"]["fixture_sha256"]:
            raise ValueError("B and C must use the same benchmark fixture")
        for pair in range(1,13):
            sequence = "BC" if pair % 2 else "CB"
            for mode in ORDER[(pair-1) % len(ORDER)]:
                for label in sequence:
                    row=sample(cwd/(label+".test"),mode,cwd,ticker)
                    row.update({"pair":pair,"variant":label,"mode":mode,"order":sequence})
                    result["samples"].append(row)
    with gzip.GzipFile(str(args.output), mode="xb", mtime=0) as f:
        f.write(json.dumps(result,ensure_ascii=False,separators=(",",":")).encode())


if __name__ == "__main__":
    main()
