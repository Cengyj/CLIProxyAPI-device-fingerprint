"""Summarize preserved Go runs; do not discard failed or skipped checks."""
from collections import Counter
import hashlib
import json
from pathlib import Path
import sys


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def go_results(path):
    counts = Counter()
    failures, skipped = [], []
    for line in path.open():
        try:
            event = json.loads(line)
        except ValueError:
            continue
        action = event.get("Action")
        if action not in {"pass", "fail", "skip", "build-fail"}:
            continue
        kind = "test" if event.get("Test") else "package"
        counts[f"{kind}_{action}"] += 1
        entry = {"package": event.get("Package", event.get("ImportPath")), "test": event.get("Test")}
        if action in {"fail", "build-fail"}:
            failures.append(entry)
        if action == "skip":
            skipped.append(entry)
    return {"path": str(path), "sha256": digest(path), "counts": counts,
            "failures": failures, "skipped": skipped}


root = Path(sys.argv[1]).resolve()
checks = root / "checks"
result = {"baseline": go_results(checks / "baseline-full.jsonl")}
for label, dirname in (("pre_review", "commercial-final"), ("final", "commercial-accepted")):
    run = checks / dirname
    result[label] = {
        "status": {key: int(code) for key, code in
                   (line.split() for line in (run / "status.tsv").read_text().splitlines())},
        "go": {p.stem: go_results(p) for p in sorted(run.glob("*.jsonl"))},
        "other": {p.name: digest(p) for p in sorted(run.iterdir()) if p.is_file() and p.suffix != ".jsonl"},
    }
start = json.loads((root / "starting-tree.json").read_text())
final = json.loads((root / "candidate-final-tree.json").read_text())
before = {row["path"]: row["sha256"] for row in start["files"]}
result["changed_production_go_files"] = [row["path"] for row in final["files"]
    if row["path"].endswith(".go") and not row["path"].endswith("_test.go")
    and before.get(row["path"]) != row["sha256"]]
result["full_vet"] = {label: {
    "exit": int((checks / f"{label}-vet.exit").read_text()),
    "output": (checks / f"{label}-vet.log").read_text(),
} for label in ("baseline", "final")}
result["extra_chat_checks"] = {label: {
    "exit": int((root / "http" / f"{label}.exit").read_text()),
    "log_sha256": digest(root / "http" / f"{label}.log"),
} for label in ("chat-extended-before", "chat-extended-after", "final-race", "chat-fuzz")}
(checks / "summary.json").write_text(json.dumps(result, indent=2) + "\n")
print(json.dumps({label: data.get("status", data.get("counts")) for label, data in result.items()
                  if isinstance(data, dict)}, indent=2))
