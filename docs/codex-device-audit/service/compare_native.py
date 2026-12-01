"""Compare native-scope receipts across modes and frozen server versions.

Only validated transport randomness is normalized. Bodies, event byte order,
status, header aliases/value order, tool IDs and integer precision remain exact.
"""

import base64
import copy
from email.utils import parsedate_to_datetime
import json
from pathlib import Path
import re
import sys
import uuid


def read(path):
    return [json.loads(line) for line in path.read_text().splitlines()]


def normalize(rows):
    rows = copy.deepcopy(rows)
    addresses, request_ids, ws_keys, ws_sessions = {}, set(), set(), set()
    for row in rows:
        request = row["request"]
        remote = request["Remote"]
        assert re.fullmatch(r"127\.0\.0\.1:[0-9]+", remote), remote
        request["Remote"] = addresses.setdefault(remote, len(addresses))
        headers = row.get("headers", {})
        if "Date" in headers:
            value, = headers.pop("Date")
            assert parsedate_to_datetime(value).tzinfo is not None
        if "X-Cpa-Trace-Id" in headers:
            value, = headers.pop("X-Cpa-Trace-Id")
            assert re.fullmatch(r"[0-9]{14}-[0-9a-f]{16}-[0-9a-f-]{36}", value), value
            assert value not in request_ids
            request_ids.add(value)
        if "Content-Length" in headers:
            assert headers["Content-Length"] == [str(len(row["reply"].encode()))]
        if row["route"] == "xai-ws":
            accept, = headers["Sec-Websocket-Accept"]
            assert len(base64.b64decode(accept, validate=True)) == 20
            headers["Sec-Websocket-Accept"] = ["validated-sha1"]
            h = request["Headers"]
            nonce, = h["Sec-Websocket-Key"]
            assert len(base64.b64decode(nonce, validate=True)) == 16
            assert nonce not in ws_keys
            ws_keys.add(nonce)
            h["Sec-Websocket-Key"] = ["validated-16-bytes"]
            session, = h["X-Grok-Conv-Id"]
            assert uuid.UUID(session).version == 4
            assert session not in ws_sessions and request["Body"]["prompt_cache_key"] == session
            ws_sessions.add(session)
            h["X-Grok-Conv-Id"] = ["validated-matching-session"]
            request["Body"]["prompt_cache_key"] = "validated-matching-session"
    return rows


def compare_modes(rows):
    first = {}
    for original in rows:
        row = copy.deepcopy(original)
        mode, phase = row.pop("mode"), row.pop("phase")
        assert mode == ("off", "device", "session", "full", "off")[phase]
        # Socket topology is compared across versions below. A new downstream
        # WS is intentionally opened in each phase; its socket number varies.
        row["request"].pop("Remote")
        key = row["route"], row.get("error_case", False)
        if key in first:
            assert row == first[key], ("mode changed public provider behavior", mode, key)
        else:
            first[key] = row


def main():
    before, after = map(Path, sys.argv[1:])
    counts = {}
    for name, count in (("native-provider-wire.jsonl", 20), ("public-provider-wire.jsonl", 25)):
        one, two = normalize(read(before / name)), normalize(read(after / name))
        assert len(one) == len(two) == count, name
        compare_modes(one)
        compare_modes(two)
        for left, right in zip(one, two):
            assert left == right, ("version changed public provider behavior", name, right["route"], right["mode"])
        counts[name] = count
    print(json.dumps({"paired_receipts": counts, "cross_mode_equal": True, "cross_version_equal": True}, indent=2))


if __name__ == "__main__":
    main()
