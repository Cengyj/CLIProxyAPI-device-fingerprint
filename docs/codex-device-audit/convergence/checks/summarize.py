"""Summarize Go JSON results without publishing complete upstream test logs."""
import collections
import hashlib
import json
from pathlib import Path
import sys


def summarize(path):
    stats = collections.Counter()
    failed = []
    skipped_packages = []
    with path.open() as source:
        for line in source:
            try:
                event = json.loads(line)
            except ValueError:
                continue
            action = event.get("Action")
            if action not in {"pass", "fail", "skip", "build-fail"}:
                continue
            kind = "test" if event.get("Test") else "package"
            stats[f"{kind}_{action}"] += 1
            if action in {"fail", "build-fail"}:
                failed.append({"package": event.get("Package", event.get("ImportPath")), "test": event.get("Test")})
            if action == "skip" and kind == "package":
                skipped_packages.append(event["Package"])
    return {"file": str(path), "sha256": digest(path), "counts": dict(stats),
            "failures": failed, "skipped_packages": sorted(skipped_packages)}


def digest(path):
    h = hashlib.sha256()
    with path.open("rb") as source:
        for block in iter(lambda: source.read(1 << 20), b""):
            h.update(block)
    return h.hexdigest()


if __name__ == "__main__":
    lab = Path(sys.argv[1])
    runs = {}
    for name in ("baseline", "pre-revocation", "final"):
        source = lab / ("commercial-" + name)
        if name == "pre-revocation" and not source.is_dir():
            continue
        status = {key: int(code) for key, code in
                  (line.split() for line in (source / "status.tsv").read_text().splitlines())}
        runs[name] = {
            "status": status,
            "checks": {p.stem: summarize(p) for p in sorted(source.glob("*.jsonl"))},
            "other_outputs": {p.name: digest(p) for p in sorted(source.iterdir())
                              if p.is_file() and p.suffix != ".jsonl"},
        }
    for path in sorted((lab / "logs").glob("*.jsonl")):
        runs[path.stem] = summarize(path)
    interrupted = lab / "commercial-baseline-fixture-error" / "full.jsonl"
    if interrupted.exists():
        runs["interrupted-fixture"] = summarize(interrupted)
        runs["interrupted-fixture"]["status"] = "Stopped after Git test fixtures inherited the wrong repository environment. Baseline rerun in its own clone."
    Path(sys.argv[2]).write_text(json.dumps(runs, indent=2) + "\n")
