"""Real public WS and HTTP ingress. Use the historical local RFC6455 receiver only."""
import gzip
import hashlib
import http.client
import json
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
import ssl
import sys
import secrets
import peer

from peer import enc, headers_body, LAB, MODEL


class WebSocketSink(peer.Sink):
    def log_message(self, *unused):
        pass

    def do_GET(self):
        from ws_receiver import serve_ws

        def digest(s):
            return hashlib.sha256(s.encode()).hexdigest()

        def public(s):
            if s.startswith('Bearer '):
                return 'synthetic credential verified'
            return s

        def append(name, row):
            with (LAB/name).open('a') as f:
                f.write(enc(row) + '\n')
        aliases = {digest(token): dict(label=member, workspace=digest('synthetic-workspace'))
                   for token, member in json.loads((LAB/'members.json').read_text()).items()}
        serve_ws(self, aliases, digest, public, lambda x: x, append)


def up_since(offset):
    with (LAB/'ws.jsonl').open() as f:
        f.seek(offset)
        return [json.loads(l) for l in f]


def offset():
    f = LAB/'ws.jsonl'
    return f.stat().st_size if f.exists() else 0


def message(text):
    return {'role': 'user', 'content': [{'type':'input_text', 'text':text}]}


def exchange(ws, obj):
    ws.send(enc(obj))
    while True:
        e = json.loads(ws.recv())
        if e['type'] == 'response.completed':
            r = e['response']
            assert r['status'] == 'completed'
            assert r['output'][0]['content'][0]['text'] == 'WS_RECEIPT/' + r['id']
            return r
        if e['type'] in ('error','response.failed','response.incomplete'):
            raise RuntimeError((e['type'],e.get('error')))


def public_ws(port, h, b):
    import websocket
    ws = websocket.create_connection(f'ws://127.0.0.1:{port}/v1/responses',
                                     header=h, timeout=12, http_proxy_host=None)
    try:
        assert ws.status == 101
        first = dict(b, type='response.create')
        first.pop('stream', None)
        r1 = exchange(ws, first)
        next_input = message('LAB/WS/1/2')
        continuation = {'type':'response.create', 'previous_response_id':r1['id'], 'input':[next_input]}
        r2 = exchange(ws, continuation)
        return [first, continuation], [r1, r2]
    finally:
        ws.close()


def client(mode):
    h, b = headers_body(1,1,[message('LAB/WS/1/1')],'conflict')
    h['Authorization'] = 'Bearer ' + (LAB/'M1.key').read_text()
    h['OpenAI-Beta'] = 'responses_websockets=2026-02-06'
    for ingress in ('ws','http'):
        start = offset()
        if ingress == 'ws':
            sent, final = public_ws(8081, h, b)
        else:
            conn = http.client.HTTPConnection('127.0.0.1', 8081, timeout=20)
            conn.request('POST','/v1/responses',enc(b).encode(),h)
            res = conn.getresponse()
            data = res.read()
            conn.close()
            if res.status != 200:
                raise RuntimeError((ingress, res.status,data[:500]))
            events=[json.loads(l[5:]) for l in data.splitlines() if l.startswith(b'data:') and l[5:].strip().startswith(b'{')]
            final = [e['response'] for e in events if e['type'] == 'response.completed']
            row = json.loads((LAB/'latest.json').read_text())
            assert len(final) == 1 and final[0]['id'] == row['response_id'] and row['member'] == 'M1'
            assert final[0]['output'][0]['content'][0]['text'] == row['receipt']
            assert not any(e['kind']=='frame' for e in up_since(start))
            with gzip.open(LAB/f'sub-{mode}-M1-http-under-ws-profile.jsonl.gz','wt') as out:
                out.write(enc(dict(mode=mode, ingress='HTTP', upstream='HTTP', sent=b, final=final, received=row))+'\n')
            continue
            sent = [b]
        upstream = up_since(start)
        frames = [e for e in upstream if e['kind']=='frame']
        terms = [e for e in upstream if e['kind']=='terminal']
        assert len(frames)==len(final) and all(f['member']=='M1' and f['previous_ok'] for f in frames)
        assert [t['response'] for t in terms] == [r['id'] for r in final]
        if len(frames)==2:
            assert frames[0]['connection'] == frames[1]['connection']
            # The ctx_pool replay path can submit a full transcript. Verify the actual first reply in that case.
            second = frames[1]['body_fields']
            if not second.get('previous_response_id'):
                assert final[0]['output'][0]['content'][0]['text'] in enc(second['input'])
        with gzip.open(LAB/f'sub-{mode}-M1-{ingress}-to-ws.jsonl.gz','wt') as out:
            out.write(enc(dict(member='M1', mode=mode, ingress=ingress, upstream='WSv2', frames=upstream,
                               sent=sent, final=final, headers={k:v for k,v in h.items() if k!='Authorization'}))+'\n')


if __name__ == '__main__':
    if sys.argv[1] == 'server':
        peer.members = json.loads((LAB/'members.json').read_text())
        peer.receipts = {}
        peer.receipt_nonce = secrets.token_hex(24)
        server = ThreadingHTTPServer(('127.0.0.2',443), WebSocketSink)
        ctx=ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        ctx.load_cert_chain(LAB/'cert.pem',LAB/'key.pem')
        server.socket=ctx.wrap_socket(server.socket,server_side=True)
        server.serve_forever()
    else:
        client(sys.argv[2])
