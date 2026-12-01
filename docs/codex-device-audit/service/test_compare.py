"""Run against a completed service wire.jsonl (or .gz) to check corrupt captures."""
import copy
import json
import sys
import unittest

import compare


def body_change(row, mutate):
    wire = row["wire"]
    body = json.loads(wire["Raw"])
    mutate(body)
    wire["Raw"] = json.dumps(body, ensure_ascii=False, separators=(",", ":"))
    if "Content-Length" in wire["Header"]:
        wire["Header"]["Content-Length"] = [str(len(wire["Raw"].encode()))]


class WireComparisonTest(unittest.TestCase):
    def test_mutations(self):
        first = "device/http-first"
        history = "device/http-history"
        ws = "device/ws-continuation"

        def direct_object(row):
            def change(body):
                meta = body["client_metadata"]
                meta[compare.TURN] = json.loads(meta[compare.TURN])
            body_change(row, change)

        def lose_precision(row):
            def change(body):
                meta = body["client_metadata"]
                turn = json.loads(meta[compare.TURN])
                self.assertEqual(turn["large"], 9007199254740993)
                turn["large"] -= 1
                meta[compare.TURN] = json.dumps(turn)
            body_change(row, change)

        def client_usage(row):
            response = json.loads(row["client_response"])
            response["usage"]["total_tokens"] += 1
            row["client_response"] = json.dumps(response)

        def repeat_header(row):
            line = row["wire"]["Header"]["X-Codex-Turn-Metadata"]
            line.append(line[0])

        def repeat_json_key(row):
            wire = row["wire"]
            wire["Raw"] = wire["Raw"].replace('"client_metadata":', '"client_metadata":null,"client_metadata":', 1)

        def wrong_parent(row):
            row["input"]["previous_response_id"] = self.rows["off/ws-first"]["wire"]["Events"][-1]["response"]["id"]

        def wrong_call(row):
            other = self.rows["off/ws-first"]["wire"]["Events"][-1]["response"]["output"][0]["call_id"]
            body_change(row, lambda body: body["input"][-1].update(call_id=other))

        def changed_conversation(row):
            row["wire"]["Header"]["Session_id"] = ["0" * 64]
            row["wire"]["Header"]["Conversation_id"] = ["0" * 64]

        probes = [
            ("outer-string-to-object", first, direct_object),
            ("lost-integer-bit", first, lose_precision),
            ("duplicate-json-key", first, repeat_json_key),
            ("extra-header-value", first, repeat_header),
            ("changed-client-usage", history, client_usage),
            ("out-of-order-events", first, lambda r: r["wire"]["Events"].reverse()),
            ("missing-client-ws-event", ws, lambda r: r["client_ws_events"].pop(1)),
            ("changed-client-ws-status", ws, lambda r: r["client_ws_events"][0]["response"].update(status="failed")),
            ("foreign-parent", ws, wrong_parent),
            ("foreign-call", ws, wrong_call),
            ("changed-credential-version", first, lambda r: r.update(credential_sha256="0" * 64)),
            ("split-conversation-headers", first, lambda r: r["wire"]["Header"].update(Conversation_id=["0" * 64])),
            ("changed-same-cache-conversation", history, changed_conversation),
            ("ordinary-projection-leaked-to-compact", "device/compact", changed_conversation),
            ("changed-original-cache", first, lambda r: body_change(r, lambda b: b.update(prompt_cache_key="changed-cache"))),
        ]
        for label, case, mutate in probes:
            with self.subTest(label=label):
                rows = copy.deepcopy(self.rows)
                mutate(rows[case])
                with self.assertRaises((AssertionError, ValueError)):
                    compare.compare_device(compare.projected(rows))


if __name__ == "__main__":
    WireComparisonTest.rows = compare.records(sys.argv.pop(1))
    compare.compare_device(compare.projected(WireComparisonTest.rows))
    unittest.main()
