"""Verify the complete factorial data and summarize paired service measurements."""
import argparse
import gzip
import itertools
import json
import math
import statistics
from pathlib import Path

VERSIONS = ("historic", "baseline", "candidate")
MODES = ("off", "device", "inject")
SHAPES = ("small", "large")


def verified(root):
    manifest = json.loads((root/"build.json").read_text())
    assert manifest["orders"] == list(map(list, itertools.permutations(VERSIONS)))
    assert manifest["mode_orders"] == list(map(list, itertools.permutations(MODES)))
    observations = {}
    for rep, mode_order in enumerate(manifest["mode_orders"], 1):
        for ver in VERSIONS:
            folder = root/f"{rep}-{ver}"
            rows = [json.loads(s) for s in (folder/"steady.jsonl").read_text().splitlines()]
            assert [(r["mode"],r["shape"]) for r in rows] == list(itertools.product(mode_order, SHAPES))
            for r in rows:
                mode, shape, count = r["mode"], r["shape"], r["count"]
                assert count == (4096 if shape == "small" else 256)
                assert (r["workers"], r["waves"], r["upstream_sends"], r["errors"], r["ws_handshakes"]) == (4, 4, count, 0, 0)
                assert len(r["resources"]) == 5 and r["cpu_ticks"] > 0
                with gzip.open(folder/f"{mode}-{shape}-ns.json.gz", "rt") as f:
                    times = sorted(json.load(f))
                assert len(times) == count and times[0] > 0
                for pct in (50,95,99):
                    val = times[(count*pct+99)//100-1]/1e6
                    assert math.isclose(val, r[f"p{pct}_ms"], abs_tol=1e-9)
                assert math.isclose(count*1e9/r["elapsed_ns"],r["rps"])
                r["cpu_ticks_per_1000"] = 1000*r["cpu_ticks"]/count
                observations[rep,ver,mode,shape] = r
    return observations


def summary(rows):
    result = {}
    for mode, shape in itertools.product(MODES, SHAPES):
        cell = {}
        for ver in VERSIONS:
            runs = [rows[rep,ver,mode,shape] for rep in range(1,7)]
            resources = [sample for r in runs for sample in r["resources"]]
            median = {k:round(statistics.median(r[k] for r in runs),4)
                      for k in ("rps","p50_ms","p95_ms","p99_ms","cpu_ticks_per_1000")}
            cell[ver] = dict(median=median, total=sum(r["count"] for r in runs),
                             input_bytes=runs[0]["input_bytes"],
                             goroutines=[min(s["goroutines"] for s in resources),max(s["goroutines"] for s in resources)],
                             rss_KiB=[min(int(s["rss_KiB"]) for s in resources),max(int(s["rss_KiB"]) for s in resources)],
                             upstream_tcp=sum(r["extra_upstream_tcp"] for r in runs))
            if mode != "off":
                ratios = [100*(rows[n,ver,mode,shape]["rps"]/rows[n,ver,"off",shape]["rps"]-1)
                          for n in range(1,7)]
                cell[ver]["vs_off_rps_pct"] = {
                    "by_round":[round(v,3) for v in ratios],
                    "median":round(statistics.median(ratios),3),
                }
        for old, new in zip(VERSIONS, VERSIONS[1:]):
            paired = {}
            for field in ("rps", "p95_ms","cpu_ticks_per_1000"):
                changes = [100*(rows[n,new,mode,shape][field]/rows[n,old,mode,shape][field]-1) for n in range(1,7)]
                paired[field] = {"by_round_pct":[round(v,3) for v in changes],
                                 "median_pct":round(statistics.median(changes),3)}
            cell[f"{old}_to_{new}"] = paired
        result[f"{mode}/{shape}"] = cell
    return result


if __name__ == "__main__":
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("directory", type=Path)
    print(json.dumps(summary(verified(p.parse_args().directory)), ensure_ascii=False, indent=2))
