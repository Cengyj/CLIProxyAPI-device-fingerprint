"""Compare the ordered four-mode service receipts with narrow clock normalization."""

import json
from pathlib import Path
import sys
import uuid

from compare import differences, parse


def project(path):
    rows = [parse(line) for line in Path(path).read_text().splitlines()]
    captured_at = int(Path(path).stat().st_mtime * 1000)
    turns = {}
    for index, row in enumerate(rows):
        wire = row["wire"]
        assert not wire.get("Rejection")
        raw = wire.pop("Raw")
        body = parse(raw)
        header = wire["Header"]
        if "Content-Length" in header:
            # Validate the exact bytes before comparing parsed JSON.
            assert header.pop("Content-Length") == [str(len(raw.encode()))]
        if "Sec-Websocket-Key" in header:
            import base64
            nonce, = header["Sec-Websocket-Key"]
            assert len(base64.b64decode(nonce, validate=True)) == 16
            header["Sec-Websocket-Key"] = ["valid-nonce"]
        times, ids = set(), set()

        def turn(value):
            if not isinstance(value, dict):
                return
            raw = value.get("turn_id")
            try:
                valid = uuid.UUID(raw).version == 7
            except (ValueError, TypeError, AttributeError):
                valid = False
            if valid:
                ids.add(raw)
                generated_at = int(uuid.UUID(raw).hex[:12], 16)
                assert captured_at - 3600000 <= generated_at <= captured_at + 60000
                value["turn_id"] = turns.setdefault(raw, "turn-" + str(len(turns)))
            if "turn_started_at_unix_ms" in value:
                stamp = value["turn_started_at_unix_ms"]
                assert type(stamp) is int and captured_at - 3600000 <= stamp <= captured_at + 60000
                times.add(stamp)
                value["turn_started_at_unix_ms"] = "valid-turn-time"

        def nested(value):
            if not isinstance(value, str):
                return value
            try:
                item = parse(value)
            except ValueError:
                return value
            turn(item)
            return {"original_carrier": "json-string", "value": item}

        metadata = body.get("client_metadata")
        if isinstance(metadata, dict):
            turn(metadata)
            if "x-codex-turn-metadata" in metadata:
                metadata["x-codex-turn-metadata"] = nested(metadata["x-codex-turn-metadata"])
        if "X-Codex-Turn-Metadata" in header:
            header["X-Codex-Turn-Metadata"] = [nested(v) for v in header["X-Codex-Turn-Metadata"]]
        # A reused WS handshake intentionally retains its first turn time while
        # the next business frame carries its own logical-call start time.
        assert len(ids) <= 1 and (wire["WS"] or len(times) <= 1), (row["case"], ids, times)
        if ids and times:
            assert times == {int(uuid.UUID(next(iter(ids))).hex[:12], 16)}, (row["case"], ids, times)
        wire["body"] = body
        reply = row["client_response"]
        converted = "/v1/chat/completions/" in row["case"] or "/v1/messages/" in row["case"]

        def client_value(raw):
            value = parse(raw)
            if converted and isinstance(value, dict):
                for key in ("created", "created_at"):
                    if key in value:
                        assert type(value[key]) is int
                        if value[key] != 0:
                            assert value[key] > 1700000000
                            value[key] = "valid-response-time"
            return value

        if reply.lstrip().startswith("{"):
            row["client_response"] = client_value(reply)
        else:
            # Retain line order and framing, including named events and [DONE].
            row["client_response"] = [client_value(line[6:]) if line.startswith("data: {") else line for line in reply.splitlines()]
    return rows


def main():
    before, after = map(project, sys.argv[1:])
    assert len(before) == len(after)
    for index, (left, right) in enumerate(zip(before, after)):
        diff = differences(left, right)
        assert not diff, (index, left["case"], diff)
    print(json.dumps({"paired_receipts": len(before), "unexplained_differences": 0}))


if __name__ == "__main__":
    main()
