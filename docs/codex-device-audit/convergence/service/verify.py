"""Compare the baseline and candidate directories produced by service/run.sh."""

import copy
import gzip
import hashlib
import json
from pathlib import Path
import shutil
import sys
import uuid


SELECTORS = ("scope", "isolation", "callers")


def read(path):
    opener = gzip.open if path.suffix == ".gz" else open
    with opener(path, "rt", encoding="utf-8") as file:
        return [json.loads(line) for line in file]


def scrub(value):
    if isinstance(value, dict):
        for key, val in value.items():
            if key.lower() in {"authorization", "x-api-key", "api_key", "access_token", "refresh_token"}:
                def tag(secret):
                    if isinstance(secret, str) and secret.startswith("alias:"):
                        return secret
                    return "sha256:" + hashlib.sha256(str(secret).encode()).hexdigest()[:16]
                value[key] = [tag(x) for x in val] if isinstance(val, list) else tag(val)
            else:
                scrub(val)
    elif isinstance(value, list):
        for item in value:
            scrub(item)


def scope_snapshot(row):
    row = copy.deepcopy(row)
    # The two runs start distinct processes; client source ports are ephemeral.
    del row["request"]["Remote"]
    if row["request"]["Path"] == "/v1/messages":
        assert row["response"].pop("created_at") > 0
    if row["route"] == "claude-file/claude-sonnet-5":
        uid, = row["request"]["Headers"].pop("X-Client-Request-Id")
        uuid.UUID(uid)
    return row


def ownership(rows, candidate):
    summary = {}
    sessions = set()
    for mode in ("off", "device", "session", "full"):
        sockets = {}
        for entry in rows:
            if entry["mode"] != mode:
                continue
            tr = entry["wire"]
            assert not tr.get("Rejection")
            sockets.setdefault(tr["Connection"], []).append(tr)
        assert len(sockets) == 4
        identities = {}
        owners = {}
        for connection, frames in sockets.items():
            assert len(frames) == 3
            first, follow, interrupt = map(lambda tr: json.loads(tr["Raw"]), frames)
            owner = first["input"][0]["content"]
            assert owner not in owners
            owners[owner] = connection
            parent = frames[0]["Events"][-1]["response"]
            assert parent["output"][0]["call_id"] == "call_shared_by_all_sockets"
            assert follow["previous_response_id"] == parent["id"]
            assert follow["input"][0]["call_id"] == parent["output"][0]["call_id"]
            assert follow["input"][0]["output"] == owner
            assert interrupt["type"] == "response.interrupt"
            assert interrupt["response_id"] == frames[1]["Events"][0]["response"]["id"]
            assert frames[2]["Events"][-1]["type"] == "response.incomplete"
            assert frames[2]["Events"][-1]["response"]["id"] == interrupt["response_id"]
            cm = first["client_metadata"]
            identities[owner] = [cm.get("session_id"), cm.get("thread_id")]
            if candidate and mode in ("session", "full"):
                public, thread = identities[owner]
                uuid.UUID(public)
                uuid.UUID(thread)
                sessions.add(public)
                for i, body in enumerate([first, follow]):
                    headers = {k.lower(): v for k, v in frames[i]["Header"].items()}
                    assert all(v == public for name in ("session-id", "session_id") for v in headers.get(name, []))
                    assert headers["thread-id"] == [thread]
                    assert headers["x-codex-window-id"] == [thread + ":0"]
                    cm = body["client_metadata"]
                    assert cm["session_id"] == public and cm["thread_id"] == thread
                    assert cm["x-codex-window-id"] == thread + ":0"
                    for nested in [cm["x-codex-turn-metadata"], *headers["x-codex-turn-metadata"]]:
                        turn = json.loads(nested)
                        assert [turn["session_id"], turn["thread_id"], turn["window_id"]] == [public, thread, thread + ":0"]
                if mode == "full":
                    assert thread == public
        if candidate and mode == "session":
            assert identities["caller-1"] == identities["caller-2"]
            assert identities["caller-3"] == identities["caller-4"]
            assert identities["caller-1"][1] != identities["caller-3"][1]
        summary[mode] = {"sockets": owners, "flat_body_session_and_thread": identities, "owner_interrupts": 4}
    if candidate:
        assert len(sessions) == 1
    return summary


def main():
    before, after, out = map(Path, sys.argv[1:])
    out.mkdir(parents=True, exist_ok=True)
    result = {}
    for label, src in [("baseline", before), ("candidate", after)]:
        result[label] = {"rows": {}}
        for selector in SELECTORS:
            dest = out / label / selector
            dest.mkdir(parents=True, exist_ok=True)
            for name in ["build.sha256", "test.log"]:
                if (src / selector / name).resolve() != (dest / name).resolve():
                    shutil.copyfile(src / selector / name, dest / name)
            assert (dest / "test.log").read_text().rstrip().endswith("PASS")
            paths = sorted((src / selector).glob("*.jsonl")) or sorted((src / selector).glob("*.jsonl.gz"))
            assert paths, selector
            for path in paths:
                rows = read(path)
                stem = path.name.split(".")[0]
                result[label]["rows"][stem] = len(rows)
                if stem == "caller-ownership":
                    result[label]["caller_ownership"] = ownership(rows, label == "candidate")
                if path.suffix == ".gz":
                    if path.resolve() != (dest / path.name).resolve():
                        shutil.copyfile(path, dest / path.name)
                    continue
                with gzip.open(dest / (path.name + ".gz"), "wt", encoding="utf-8") as file:
                    for row in rows:
                        scrub(row)
                        file.write(json.dumps(row, separators=(",", ":"), ensure_ascii=False) + "\n")
    count = 0
    for filename in ["scope.jsonl", "compatible-scope.jsonl"]:
        before_path = before / "scope" / filename
        after_path = after / "scope" / filename
        if not before_path.exists():
            before_path = before_path.with_suffix(".jsonl.gz")
        if not after_path.exists():
            after_path = after_path.with_suffix(".jsonl.gz")
        one = read(before_path)
        two = read(after_path)
        assert len(one) == len(two)
        for baseline, candidate in zip(one, two):
            if before_path.suffix == ".gz" and after_path.suffix != ".gz":
                scrub(candidate)
            if after_path.suffix == ".gz" and before_path.suffix != ".gz":
                scrub(baseline)
            assert scope_snapshot(baseline) == scope_snapshot(candidate), candidate["route"]
        count += len(one)
    assert count == 20
    result["paired_provider_requests_and_responses"] = count
    (out / "summary.json").write_text(json.dumps(result, indent=2, sort_keys=True))


if __name__ == "__main__":
    main()
