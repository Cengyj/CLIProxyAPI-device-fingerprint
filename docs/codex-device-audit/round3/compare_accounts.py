"""Compare the two multi-account service captures after verifying ID and socket ownership."""
import argparse
import base64
import gzip
import json
from pathlib import Path
import sys

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "service"))
from compare import TURN, differences, event_ids, field_headers, issued, item_ids, nested, parent_ids, parse, response_ids


def project(path):
    open_file = gzip.open if path.suffix == ".gz" else open
    rows = {}
    with open_file(path, "rt") as src:
        for line in src:
            r = parse(line)
            key = (r["session"], r["cycle"], r["turn"])
            assert key not in rows, key
            rows[key] = r
    phases = ("off", "device", "inject", "rollback")
    aliases = ("one", "two", "three", "four", "outside")
    expected = {(f"{phase}-{alias}-{lane}", cycle, n) for phase in phases for alias in aliases
                for lane in range(4) for cycle in range(1, 33 if phase == "inject" else 2) for n in (1, 2)}
    assert rows.keys() == expected
    prior, previous_message, result, response_set, owners = {}, {}, {}, set(), {}
    for key in sorted(rows):
        session, cycle, turn = key
        phase, alias, lane = session.split("-")
        r = rows[key]
        w = r["wire"]
        ws = int(lane) >= 2
        assert (r["phase"], r["credential"], w["WS"]) == (phase, alias, ws)
        assert w["Path"] == "/backend-api/codex/responses" and not w.get("Rejection")
        peer = owners.setdefault(w["Connection"], key)
        assert peer == ((session, 1, 1) if ws else key), ("unexpected physical socket", key, peer)
        b, h = parse(w["Raw"]), field_headers(w["Header"])
        assert b["prompt_cache_key"] == session and h["authorization"] == ["alias:" + alias]
        assert h["chatgpt-account-id"] == ["workspace-b" if alias == "outside" else "workspace-a"]
        if ws:
            nonce, = h.pop("sec-websocket-key")
            assert len(base64.b64decode(nonce, validate=True)) == 16
        if "content-length" in h:
            assert h.pop("content-length") == [str(len(w["Raw"].encode()))]
        h[TURN] = [nested(v) for v in h[TURN]]
        b["client_metadata"][TURN] = nested(b["client_metadata"][TURN])
        ids = issued(w["Events"][-1]["response"], "audit")
        assert ids["response"] not in response_set
        response_set.add(ids["response"])
        if cycle > 1:
            # HTTP repeats the supplied transcript on its history turn. WS sends
            # just the new tool output on the second turn, tied to its parent.
            for body in (r["input"], b):
                historical = [x for x in body["input"] if x.get("role") == "assistant"]
                if turn == 1 or not ws:
                    item, = historical
                    item_ids(item, previous_message[session])
                else:
                    assert historical == []
        if turn == 1:
            assert ids["type"] == "function_call"
            prior[session] = ids
        else:
            assert ids["type"] == "message"
            parent_ids(r["input"], prior[session], True)
            parent_ids(b, prior[session], ws)
            output, = [item for item in b["input"] if item["type"] == "function_call_output"]
            assert output["output"] == session
            previous_message[session] = ids
        assert (r["issued_parent"], r["issued_call"]) == (prior[session]["response"], prior[session]["call"])
        client = response_ids(r["client"], ids)
        events = event_ids(w["Events"], ids)
        if ws:
            downstream = event_ids(r["client_events"], ids)
            assert not differences(downstream[-1]["response"], client)
        else:
            assert r["client_events"] is None
            downstream = None
        result[key] = dict(body=b, headers=h, input=r["input"], client=client, events=events, downstream=downstream)
    assert len(owners) == 740  # 700 HTTP sends and 40 retained WS connections
    return result


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("baseline", type=Path)
    parser.add_argument("candidate", type=Path)
    args = parser.parse_args()
    baseline, candidate = project(args.baseline), project(args.candidate)
    for case in sorted(baseline):
        diff = differences(baseline[case], candidate[case])
        if diff:
            raise ValueError(f"{case}: {diff}")
    print(json.dumps({"pairs": len(baseline), "conversations_per_version": 80, "tool_exchanges_per_version": 700, "unexplained_differences": 0}))
