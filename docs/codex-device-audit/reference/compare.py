"""Verify the reference gateway against its own disabled/enabled captures."""
import copy
import gzip
import importlib.util
import json
import re
import sys
from pathlib import Path

module = importlib.util.spec_from_file_location("wire", Path(__file__).parents[1] / "service/compare.py")
wire = importlib.util.module_from_spec(module)
module.loader.exec_module(wire)


def project(row, first):
    observed = row["wire"]
    h = wire.field_headers(observed["Headers"])
    b = wire.parse(observed["Body"])
    assert h.pop("content-length") == [str(len(observed["Body"].encode()))]
    if wire.TURN in h:
        h[wire.TURN] = [wire.nested(v) for v in h[wire.TURN]]
    meta = b.get("client_metadata")
    if isinstance(meta, dict) and wire.TURN in meta:
        meta[wire.TURN] = wire.nested(meta[wire.TURN])

    source = copy.deepcopy(row["source"])
    response = wire.parse(observed["Returned"])
    ids = wire.issued(response, "reference")
    if row["case"] == "http-history":
        parent = wire.issued(wire.parse(first["wire"]["Returned"]), "reference")
        assert parent["type"] == "function_call" and ids["type"] == "message"
        first_h = wire.field_headers(first["wire"]["Headers"])
        for name in ("authorization", "chatgpt-account-id", "session_id"):
            assert h[name] == first_h[name]
        wire.parent_ids(source, parent, True)
        wire.parent_ids(b, parent, row["passthrough"])
    return {
        "body": b, "header": h, "path": observed["Path"], "input": source,
        "returned": wire.response_ids(response, ids), "client": wire.client_result(row["client_result"], ids),
    }


def verify(rows):
    index = {}
    issued = set()
    for row in rows:
        key = row["passthrough"], row["step"], row["case"]
        assert key not in index and row["account_id"] == 1 and row["api_key_id"] == 41
        response_id = wire.parse(row["wire"]["Returned"])["id"]
        assert response_id not in issued
        issued.add(response_id)
        index[key] = row
    cases = ("http-first", "http-history", "none", "partial", "invalid", "compact")
    assert set(index) == {(p, s, c) for p in (False, True) for s in range(4) for c in cases}
    device, = wire.field_headers(index[False, 1, "http-first"]["wire"]["Headers"])[wire.INSTALL]
    for (passthrough, step, case), row in index.items():
        data = project(row, index[passthrough, step, "http-first"])
        if step == 0:
            continue
        base = project(index[passthrough, 0, case], index[passthrough, 0, "http-first"])
        expect = copy.deepcopy(base)
        if case == "compact" and passthrough:
            # The gateway namespaces a newly generated compact session in these
            # passthrough captures. All other compact fields still compare.
            for value in (base["header"]["session_id"], data["header"]["session_id"]):
                assert len(value) == 1 and re.fullmatch(r"[0-9a-f]{16}", value[0])
            expect["header"]["session_id"] = data["header"]["session_id"]
        elif step in (1, 3) and case != "compact":
            meta = expect["body"].setdefault("client_metadata", {})
            meta[wire.INSTALL] = device
            if wire.TURN in meta:
                turn = meta[wire.TURN]
                if turn["carrier"] == "invalid-string":
                    turn = meta[wire.TURN] = {"carrier": "json-string", "content": {}}
                assert turn["carrier"] == "json-string" and isinstance(turn["content"], dict)
                turn["content"]["installation_id"] = device
            expect["header"][wire.INSTALL] = [device]
            for turn in expect["header"][wire.TURN]:
                assert turn["carrier"] == "json-string" and isinstance(turn["content"], dict)
                turn["content"]["installation_id"] = device
        mismatch = wire.differences(expect, data)
        assert not mismatch, (passthrough, step, case, mismatch)
        print(json.dumps({"passthrough": passthrough, "step": step, "case": case,
                          "off_delta": wire.differences(base, data)}, ensure_ascii=False))


if __name__ == "__main__":
    path = sys.argv[1]
    with (gzip.open if path.endswith(".gz") else open)(path, "rt", encoding="utf8") as src:
        verify(map(wire.parse, src))
