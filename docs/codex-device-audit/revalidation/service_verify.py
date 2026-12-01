"""Recheck current-baseline service probes and preserve their scrubbed receipts."""

import importlib.util
import json
from pathlib import Path
import sys


def main():
    helper = Path(__file__).resolve().parents[1] / "convergence/service/verify.py"
    spec = importlib.util.spec_from_file_location("service_receipts", helper)
    receipts = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(receipts)
    receipts.main()
    before, after, out = map(Path, sys.argv[1:])
    result = json.loads((out / "summary.json").read_text())
    # Unlike the older experiment, this baseline already implements public
    # convergence. Validate it against the same invariants as the candidate.
    receipts.ownership(receipts.read(before / "callers/caller-ownership.jsonl"), True)
    for mode in ("off", "device", "session", "full"):
        assert (
            result["baseline"]["caller_ownership"][mode]["flat_body_session_and_thread"]
            == result["candidate"]["caller_ownership"][mode]["flat_body_session_and_thread"]
        )
    for label, source in (("baseline", before), ("candidate", after)):
        rows = receipts.read(source / "scope/credential-lifecycle.jsonl")
        assert len(rows) == 5
        assert [row["public_status"] for row in rows] == [200, 200, 400, 200, 400]
        assert [row["upstream_sends"] for row in rows] == [1, 1, 0, 1, 0]
        assert len({row["claude_mtime"] for row in rows}) == 1
        assert len({row["claude_sha256"] for row in rows}) == 1
        # Each process creates its own fixture. Validate intra-run immutability
        # above, then normalize only the independent fixture's timestamp.
        for row in rows:
            del row["claude_mtime"]
        result[label]["credential_lifecycle"] = rows
    assert result["baseline"]["credential_lifecycle"] == result["candidate"]["credential_lifecycle"]
    result["public_identity_values_equal_across_versions"] = True
    (out / "summary.json").write_text(json.dumps(result, indent=2, sort_keys=True))
    print("PASS: 20 provider pairs, four-mode caller ownership and five lifecycle stages")


if __name__ == "__main__":
    main()
