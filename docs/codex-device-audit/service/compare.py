"""Compare actual wire captures. Fails closed on duplicates or unaccounted differences."""
import base64
import copy
import gzip
import json
import re
import sys
from decimal import Decimal

INSTALL = "x-codex-installation-id"
TURN = "x-codex-turn-metadata"


def unique(pairs):
    result = {}
    for k, v in pairs:
        if k in result:
            raise ValueError(f"duplicate JSON key {k!r}")
        result[k] = v
    return result


def parse(raw):
    def invalid_number(token):
        raise json.JSONDecodeError("non-JSON number", token, 0)
    return json.loads(raw, object_pairs_hook=unique, parse_float=Decimal, parse_constant=invalid_number)


def records(path):
    opener = gzip.open if path.endswith(".gz") else open
    with opener(path, "rt", encoding="utf8") as source:
        rows = {}
        for line in source:
            v = parse(line)
            assert v["case"] not in rows
            rows[v["case"]] = v
        return rows


def nested(value):
    """Keep the outer wire type even when a string contains valid JSON."""
    if not isinstance(value, str):
        return {"carrier": "direct", "content": value}
    try:
        return {"carrier": "json-string", "content": parse(value)}
    except json.JSONDecodeError:
        return {"carrier": "invalid-string", "content": value}


def field_headers(raw):
    h = {k.lower(): list(v) for k, v in raw.items()}
    assert len(h) == len(raw), "ambiguous header casing in capture"
    assert all(isinstance(v, list) and all(isinstance(s, str) for s in v) for v in raw.values())
    return h


def differences(old, new, prefix=""):
    if type(old) is type(new) and isinstance(old, (dict, list)):
        if isinstance(old, list):
            if len(old) != len(new):
                return {prefix: [old, new]}
            return {k: v for i in range(len(old)) for k, v in differences(old[i], new[i], f"{prefix}/{i}").items()}
        found = {}
        for k in sorted(old.keys() | new.keys()):
            pn = prefix + "/" + k.replace("~", "~0").replace("/", "~1")
            if k not in old:
                found[pn] = [{"absent": True}, new[k]]
            elif k not in new:
                found[pn] = [old[k], {"absent": True}]
            else:
                found.update(differences(old[k], new[k], pn))
        return found
    return {} if type(old) is type(new) and old == new else {prefix: [old, new]}


def issued(response, family):
    """Validate the actual receiver's issuance convention before aliasing IDs."""
    match = re.fullmatch(rf"resp_{family}_([1-9][0-9]*)", response["id"])
    assert match, ("unissued response", response.get("id"))
    seq = match[1]
    item, = response["output"]
    ids = {"response": response["id"], "type": item["type"], "item": item["id"]}
    if item["type"] == "function_call":
        call = f"call_audit_{seq}" if family == "audit" else f"fc_reference_{seq}"
        expected_item = f"fc_audit_{seq}" if family == "audit" else f"fc_{call}"
        assert item["call_id"] == call and item["id"] == expected_item
        ids["call"] = call
    else:
        assert item["type"] == "message" and "call_id" not in item
        expected_item = f"msg_audit_{seq}" if family == "audit" else f"msg_{response['id']}"
        assert item["id"] == expected_item
    return ids


def item_ids(item, ids):
    assert item["type"] == ids["type"] and item["id"] == ids["item"]
    item["id"] = "@issued-item"
    if ids["type"] == "function_call":
        assert item["call_id"] == ids["call"]
        item["call_id"] = "@issued-call"
    else:
        assert "call_id" not in item


def response_ids(response, ids, created=False):
    assert response["id"] == ids["response"]
    response["id"] = "@issued-response"
    if created:
        assert response["output"] == []
    else:
        item, = response["output"]
        item_ids(item, ids)
    return response


def event_ids(events, ids):
    assert [v["type"] for v in events] == [
        "response.created", "response.output_item.done", "response.completed",
    ], "unexpected event order, missing event or duplicate delivery"
    response_ids(events[0]["response"], ids, created=True)
    assert type(events[1]["output_index"]) is int and events[1]["output_index"] == 0
    item_ids(events[1]["item"], ids)
    response_ids(events[2]["response"], ids)
    assert not differences(events[1]["item"], events[2]["response"]["output"][0])
    return events


def client_result(raw, ids):
    if not raw.startswith("data:"):
        return {"format": "json", "response": response_ids(parse(raw), ids)}
    # The receiver fixture emits a single JSON data line per SSE event.
    blocks = raw.strip().split("\n\n")
    assert all(block.startswith("data:") and "\n" not in block for block in blocks)
    return {"format": "sse", "events": event_ids([parse(b[5:]) for b in blocks], ids)}


def parent_ids(body, ids, include_parent):
    if include_parent:
        assert body["previous_response_id"] == ids["response"]
        body["previous_response_id"] = "@returned-parent"
    else:
        assert "previous_response_id" not in body
    results = 0
    for inp in body["input"]:
        if inp["type"] in ("function_call", "function_call_output"):
            assert inp["call_id"] == ids["call"]
            inp["call_id"] = "@returned-call"
            if "id" in inp:
                assert inp["id"] == ids["item"]
                inp["id"] = "@returned-item"
            results += inp["type"] == "function_call_output"
    assert results == 1, "continuation must submit the issued tool result once"


def projected(rows):
    result = {}
    seen = set()
    turns = ("http-first", "http-history", "ws-first", "ws-continuation")
    shapes = ("none", "partial", "invalid", "scalar", "null", "empty", "encoded-null", "array", "compact", "sse")
    matrix = {f"{stage}/{scenario}" for stage in ("off", "device") for scenario in turns + shapes}
    matrix.update("rollback/" + scenario for scenario in turns)
    matrix.update(("restart", "admin-filter", "isolation-two", "isolation-three", "isolation-four", "isolation-outside"))
    assert rows.keys() == matrix, ("capture cases", rows.keys() ^ matrix)
    for case, row in rows.items():
        w = row["wire"]
        assert not w.get("Rejection") and w["Case"] == case
        stage = case.split("/")[0]
        assert row["mode"] == ("off" if stage in ("off", "rollback") else "device")
        assert row["credential_file"] == "selected.json" and re.fullmatch(r"[0-9a-f]{64}", row["credential_sha256"])
        b = parse(w["Raw"])
        h = field_headers(w["Header"])
        if "content-length" in h:
            assert h.pop("content-length") == [str(len(w["Raw"].encode()))]
        if w["WS"]:
            nonce, = h.pop("sec-websocket-key")
            assert len(base64.b64decode(nonce, validate=True)) == 16
        if TURN in h:
            h[TURN] = [nested(v) for v in h[TURN]]
        if isinstance(b.get("client_metadata"), dict) and TURN in b["client_metadata"]:
            b["client_metadata"][TURN] = nested(b["client_metadata"][TURN])
        source = copy.deepcopy(row["input"])
        events = copy.deepcopy(w["Events"])
        ids = issued(events[-1]["response"], "audit")
        assert ids["response"] not in seen, "receiver reused a response ID"
        seen.add(ids["response"])
        if case.endswith(("/http-history", "/ws-continuation")):
            first = rows[case.split("/")[0] + ("/ws-first" if w["WS"] else "/http-first")]
            parent = issued(first["wire"]["Events"][-1]["response"], "audit")
            assert parent["type"] == "function_call" and ids["type"] == "message"
            for name in ("authorization", "chatgpt-account-id"):
                assert h[name] == field_headers(first["wire"]["Header"])[name]
            assert parse(first["wire"]["Raw"])["prompt_cache_key"] == b["prompt_cache_key"]
            if w["WS"]:
                assert first["wire"]["Connection"] == w["Connection"]
            parent_ids(source, parent, True)
            parent_ids(b, parent, w["WS"])
        client = client_result(row["client_response"], ids)
        ws_events = copy.deepcopy(row["client_ws_events"])
        if w["WS"]:
            ws_events = event_ids(ws_events, ids)
            assert not differences(ws_events[-1]["response"], client["response"])
        else:
            assert ws_events is None
        result[case] = {
            "body": b, "header": h, "path": w["Path"], "ws": w["WS"],
            "input": source, "input_headers": field_headers(row["headers"]),
            "credential_file": row["credential_file"], "credential_sha256": row["credential_sha256"],
            "events": event_ids(events, ids), "client": client, "client_ws_events": ws_events,
        }
    return result


def compare_device(projected_rows):
    detail = {}
    ordinary_cache_ids = {}
    for case, observed in projected_rows.items():
        if case.startswith("rollback/"):
            control = projected_rows["off/" + case.split("/", 1)[1]]
            assert not differences(control, observed), ("rollback", case, differences(control, observed))
            continue
        if not case.startswith("device/"):
            continue
        control = projected_rows["off/" + case.split("/", 1)[1]]
        expected = copy.deepcopy(control)
        dev = projected_rows["device/http-first"]["body"]["client_metadata"][INSTALL]
        meta = expected["body"].get("client_metadata")
        if not isinstance(meta, dict):
            meta = expected["body"]["client_metadata"] = {}
        meta[INSTALL] = dev
        if TURN in meta:
            turn = meta[TURN]
            if turn["carrier"] == "json-string" and isinstance(turn["content"], dict):
                turn["content"]["installation_id"] = dev
            elif turn["carrier"] != "direct":
                meta[TURN] = {"carrier": "json-string", "content": {"installation_id": dev}}
            else:
                del meta[TURN]
        h = expected["header"]
        h[INSTALL] = [dev]
        if TURN in h:
            h[TURN] = [v for v in h[TURN] if v["carrier"] == "json-string" and isinstance(v["content"], dict)]
            for value in h[TURN]:
                value["content"]["installation_id"] = dev
            if not h[TURN]:
                del h[TURN]
        # Current ordinary native Responses HTTP projects these headers after
        # installation convergence. This fixture always has an authenticated
        # caller, a reliable selected member and one nonblank original cache.
        # Compact, WS and administrator-rule cases retain their own contracts.
        if not expected["ws"] and expected["path"] == "/backend-api/codex/responses":
            cache = control["input"].get("prompt_cache_key")
            assert isinstance(cache, str) and cache.strip()
            projected_session = observed["header"].get("session_id")
            assert isinstance(projected_session, list) and len(projected_session) == 1
            digest = projected_session[0]
            assert re.fullmatch(r"[0-9a-f]{64}", digest), (case, projected_session)
            previous = ordinary_cache_ids.setdefault(cache, digest)
            assert previous == digest, ("ordinary cache changed conversation", cache)
            assert len(set(ordinary_cache_ids.values())) == len(ordinary_cache_ids)
            for name in ("session-id", "session_id", "conversation_id", "thread-id", "x-client-request-id"):
                h.pop(name, None)
            h["session_id"] = [digest]
            h["conversation_id"] = [digest]
        mismatch = differences(expected, observed)
        assert not mismatch, (case, mismatch)
        detail[case] = differences(control, observed)
    return detail


if __name__ == "__main__":
    before, after = map(records, sys.argv[1:3])
    assert before.keys() == after.keys()
    base, candidate = map(projected, [before, after])
    for label, values in [("baseline", base), ("candidate", candidate)]:
        delta = compare_device(values)
        print(json.dumps({label: delta}, ensure_ascii=False, sort_keys=True))
    for case in base:
        changes = differences(base[case], candidate[case])
        assert not changes, (case, changes)
    print(json.dumps({"verified_base_candidate_pairs":len(base), "unexplained_differences":0}))
