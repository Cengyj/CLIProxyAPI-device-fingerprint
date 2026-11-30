"""Summarize verify.sh output, keeping failing and skipped test names and source evidence."""
import argparse
from collections import Counter
import hashlib
import json
from pathlib import Path
import re


def sha(path):
    h = hashlib.sha256()
    with path.open("rb") as f:
        for block in iter(lambda: f.read(1 << 20), b""):
            h.update(block)
    return h.hexdigest()


def summarize(path):
    packages, top, subs = {}, Counter(), Counter()
    active, exceptions, empty, unmatched, races = {}, [], set(), set(), set()
    with path.open() as f:
        for line in f:
            r = json.loads(line)
            package = r.get("Package", "").removeprefix("github.com/router-for-me/CLIProxyAPI/v8/")
            what, name = r["Action"], r.get("Test")
            if what == "run" and name:
                active[package, name] = ""
            elif what == "output":
                text = r["Output"].strip()
                if "[no test files]" in text:
                    empty.add(package)
                if "[no tests to run]" in text or "testing: warning: no tests to run" in text:
                    unmatched.add(package)
                if "WARNING: DATA RACE" in text:
                    races.add(package)
                if name and re.search(r'(?:\.go:\d+:|panic:|fatal error:)', text):
                    active[package, name] = text[:512]
            elif what in ("skip", "pass", "fail"):
                if not name:
                    packages[package] = what
                    continue
                (subs if "/" in name else top)[what] += 1
                reason = active.pop((package, name), "")
                if what != "pass":
                    exceptions.append(dict(package=package, test=name, status=what, detail=reason))
    return dict(packages=Counter(packages.values()), top_level=top, subtests=subs, exceptions=exceptions,
                no_test_files=sorted(empty), no_matching_tests=sorted(unmatched-empty), data_race=sorted(races),
                raw_sha256=sha(path))


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("output_dir", type=Path)
    args = parser.parse_args()
    p = args.output_dir
    statuses = dict(line.split("\t") for line in (p/"status.tsv").read_text().splitlines())
    results = {name: dict(exit=int(code)) for name, code in statuses.items()}
    for name in ("full", "device", "barriers", "race", "race-auth"):
        results[name].update(summarize(p/(name+".jsonl")))
    for name, log in (("vet", "vet.txt"), ("whitespace", "whitespace.txt"), ("fuzz", "fuzz.txt"), ("build", "native.sha256")):
        f = p/log
        results[name]["output"] = [line.replace(str(p), "<output>") for line in f.read_text().splitlines()]
    print(json.dumps(results, ensure_ascii=False, indent=2))
