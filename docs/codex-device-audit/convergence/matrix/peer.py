"""Synthetic client and receiving upstream for /v1/responses. Both run in --network none."""
import gzip
import hashlib
import http.client
import json
import re
import secrets
import ssl
import sys
import time
import uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

LAB = Path('/lab')
MODEL = 'gpt-6.2-sol'
TURN = 'x-codex-turn-metadata'
INSTALL = 'x-codex-installation-id'
WINDOW = 'x-codex-window-id'


def enc(value):
    return json.dumps(value, separators=(',', ':'), ensure_ascii=False)


def identifier(chat, name, turn=0):
    return str(uuid.uuid5(uuid.NAMESPACE_DNS, f'convergence.test/{chat}/{name}/{turn}'))


def headers_body(chat, turn, history, case):
    session = identifier(chat, 'session')
    thread = identifier(chat, 'thread')
    request_id = identifier(chat, 'request', turn)
    shape = (chat - 1) % 4
    tm = {'thread_source': 'cli', 'thread_id': thread, 'window_id': thread + ':0',
          'session_id': session, 'turn_id': identifier(chat, 'turn', turn),
          'turn_started_at_unix_ms': 1796000000000 + chat * 10 + turn}
    cm = {'session_id': session, 'thread_id': thread, WINDOW: thread + ':0'}
    h = {'User-Agent': 'codex_cli_rs/0.146.0 (Linux; arm64) Terminal',
         'originator': 'codex_cli_rs', 'version': '0.146.0', 'session_id': session,
         'session-id': session, 'conversation_id': session, 'thread-id': thread,
         WINDOW: thread + ':0', 'x-client-request-id': request_id,
         'Content-Type': 'application/json', 'Accept': 'text/event-stream'}
    if shape in (0, 2):
        h[INSTALL] = identifier(chat, 'installation')
    if shape == 0:
        cm[INSTALL] = tm['installation_id'] = h[INSTALL]
    if shape in (0, 3):
        cm[TURN] = enc(tm)
        h[TURN] = enc(tm)
    if case in ('conflict', 'rules', 'rules-absent'):
        h['session_id'] = 'incoming-underscore'
        h['session-id'] = 'incoming-dash'
        cm['session_id'] = 'original-body-root'
        h[TURN] = enc(dict(tm, session_id='incoming-header-turn'))
        cm[TURN] = enc(dict(tm, session_id='original-body-turn',
                            large_counter=9007199254740993123, note='quoted "field"'))
    if case == 'rules-absent':
        del cm['thread_id']
    if case.startswith('edge'):
        cm[TURN] = h[TURN] = {'edge-bad': '{broken', 'edge-array': '[]',
                                'edge-empty': '', 'edge-object': '{}'}[case]
    b = {'model': MODEL, 'instructions': 'Return the local receipt.', 'input': history,
         'stream': case not in ('json', 'compact'), 'store': False,
         'prompt_cache_key': session if chat % 3 else identifier(chat, 'explicit-cache')}
    if shape != 1 or case != 'main':
        b['client_metadata'] = cm
    if case == 'compact':
        del b['stream']
    return h, b


class Sink(BaseHTTPRequestHandler):
    protocol_version = 'HTTP/1.1'

    def log_message(self, *unused):
        pass

    def reply(self, code, media_type, data):
        self.send_response(code)
        self.send_header('Content-Type', media_type)
        self.send_header('Content-Length', str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_POST(self):
        if self.path not in ('/backend-api/codex/responses', '/backend-api/codex/responses/compact', '/v1/responses'):
            self.reply(404, 'text/plain', b'unexpected path')
            return
        if self.headers.get('Transfer-Encoding') == 'chunked':
            raw = bytearray()
            while True:
                size = int(self.rfile.readline().split(b';')[0], 16)
                if size == 0:
                    self.rfile.readline()
                    break
                raw.extend(self.rfile.read(size))
                self.rfile.readline()
        else:
            raw = self.rfile.read(int(self.headers['Content-Length']))
        if self.headers.get('Content-Encoding') == 'gzip':
            raw = gzip.decompress(raw)
        if self.headers.get('Content-Encoding') == 'zstd':
            self.reply(415, 'text/plain', b'unsupported content encoding')
            return
        body = json.loads(raw)
        token = self.headers.get('Authorization', '').removeprefix('Bearer ')
        member = members.get(token)
        workspace_ok = self.headers.get('chatgpt-account-id') == 'synthetic-workspace'
        if self.path == '/v1/responses':
            workspace_ok = self.headers.get('Host') == 'api.openai.com' and not self.headers.get('chatgpt-account-id')
        if not member or not workspace_ok:
            self.reply(403, 'text/plain', b'credential mismatch')
            return
        inp = body['input']
        user_texts = [p['text'] for m in inp if m.get('role') == 'user' for p in m['content']]
        assistant = [p['text'] for m in inp if m.get('role') == 'assistant' for p in m['content']]
        case, chat, turn = re.fullmatch(r'LAB/(.+)/(\d+)/(\d+)', user_texts[-1]).groups()
        chat, turn = int(chat), int(turn)
        expected = [receipts.get((member, case, chat, i)) for i in range(1, turn)]
        if assistant != expected or len(user_texts) != turn:
            self.reply(409, 'text/plain', b'previous receipt mismatch')
            return
        # Use identical test transcripts in paired modes, including server-issued receipts.
        receipt = hashlib.sha256(f'{receipt_nonce}/{case}/{chat}/{turn}'.encode()).hexdigest()[:24]
        receipts[(member, case, chat, turn)] = receipt
        rid, mid = 'resp_' + secrets.token_hex(10), 'msg_' + secrets.token_hex(10)
        part = {'type': 'output_text', 'text': receipt, 'annotations': []}
        item = {'id': mid, 'type': 'message', 'role': 'assistant', 'status': 'completed',
                'content': [part]}
        result = {'id': rid, 'object': 'response', 'created_at': int(time.time()),
                  'model': body['model'], 'status': 'completed', 'output': [item],
                  'usage': {'input_tokens': 3, 'output_tokens': 1, 'total_tokens': 4}}
        snapshot = {'path': self.path, 'member': member, 'workspace_ok': workspace_ok,
                    'tls': self.connection.version(), 'raw': raw.decode(),
                    'headers': [(k.lower(), v) for k, v in self.headers.raw_items()
                                if k.lower() not in ('authorization', 'cookie')],
                    'receipt': receipt, 'response_id': rid, 'history_ok': True}
        snapshot['credential_variant'] = ('ambiguous' if token.startswith('synthetic-ambiguous-')
                                          else 'rotated' if token.endswith('-rotated') else 'initial')
        (LAB/'latest.json').write_text(enc(snapshot))
        if self.path.endswith('/compact'):
            self.reply(200, 'application/json', enc(result).encode())
            return
        events = [
            ('response.created', {'response': dict(result, status='in_progress', output=[])}),
            ('response.output_item.added', {'output_index': 0, 'item': dict(item, status='in_progress', content=[])}),
            ('response.content_part.added', {'output_index': 0, 'content_index': 0, 'item_id': mid, 'part': dict(part, text='')}),
            ('response.output_text.delta', {'output_index': 0, 'content_index': 0, 'item_id': mid, 'delta': receipt}),
            ('response.output_text.done', {'output_index': 0, 'content_index': 0, 'item_id': mid, 'text': receipt}),
            ('response.content_part.done', {'output_index': 0, 'content_index': 0, 'item_id': mid, 'part': part}),
            ('response.output_item.done', {'output_index': 0, 'item': item}),
            ('response.completed', {'response': result})]
        sse = ''.join('event: ' + name + '\ndata: ' + enc(dict(data, type=name, sequence_number=i))
                      + '\n\n' for i, (name, data) in enumerate(events))
        self.reply(200, 'text/event-stream', sse.encode())


def run_client(project, mode, member, cases):
    key = (LAB / ('cpa.key' if project != 'sub' else member + '.key')).read_text().strip()
    port = 8317 if project != 'sub' else 8080
    for case in cases:
        with gzip.open(LAB/f'{project}-{mode}-{member}-{case}.jsonl.gz', 'wt') as out:
            for chat in range(1, 21 if case == 'main' else 2):
                history = []
                for turn in range(1, 6 if case == 'main' else (3 if case == 'json' else 2)):
                    if turn == 3:
                        call_id = identifier(chat, 'call')
                        history.extend([{'type': 'function_call', 'id': 'fc_'+identifier(chat, 'item'),
                                         'call_id': call_id, 'name': 'local_tool', 'arguments': '{}'},
                                        {'type': 'function_call_output', 'call_id': call_id, 'output': 'local tool receipt'}])
                    history.append({'role': 'user', 'content': [{'type': 'input_text', 'text': f'LAB/{case}/{chat}/{turn}'}]})
                    h, b = headers_body(chat, turn, history, case)
                    raw = enc(b)
                    conn = http.client.HTTPConnection('127.0.0.1', port, timeout=60)
                    path = '/v1/responses' + ('/compact' if case == 'compact' else '')
                    conn.request('POST', path, raw.encode(), dict(h, Authorization='Bearer ' + key))
                    res = conn.getresponse()
                    data = res.read()
                    conn.close()
                    if res.status != 200:
                        raise RuntimeError((project, case, chat, turn, res.status, data[:400]))
                    if case in ('json', 'compact'):
                        result = json.loads(data)
                        completed = 1
                    else:
                        events = [json.loads(line[5:]) for line in data.splitlines()
                                  if line.startswith(b'data:') and line[5:].strip().startswith(b'{')]
                        done = [e for e in events if e['type'] == 'response.completed']
                        completed = len(done)
                        result = done[0]['response'] if done else {}
                    row = json.loads((LAB/'latest.json').read_text())
                    text = result['output'][0]['content'][0]['text']
                    assert (completed, result['status'], text, member, result['id']) == (1, 'completed', row['receipt'], row['member'], row['response_id'])
                    assert row['path'] == '/backend-api/codex/responses' + ('/compact' if case == 'compact' else '')
                    row.update(project=project, mode=mode, case=case, chat=chat, turn=turn,
                               input_raw=raw, input_headers=h, final=result, completed_count=completed, http_status=res.status)
                    out.write(enc(row) + '\n')
                    history.append({'role': 'assistant', 'content': [{'type': 'output_text', 'text': text}]})


if __name__ == '__main__':
    if sys.argv[1] == 'sink':
        members = json.loads((LAB/'members.json').read_text())
        receipts = {}
        receipt_nonce = secrets.token_hex(24)
        server = ThreadingHTTPServer(('127.0.0.1', 443), Sink)
        ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        ctx.load_cert_chain(LAB/'cert.pem', LAB/'key.pem')
        server.socket = ctx.wrap_socket(server.socket, server_side=True)
        server.serve_forever()
    elif sys.argv[1] == 'client':
        run_client(*sys.argv[2:5], sys.argv[5:])
