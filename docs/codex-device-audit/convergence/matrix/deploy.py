"""Offline Docker deployment. Start sink first, run baseline, sub and CPA phases, then stop."""
import argparse
import base64
import hashlib
import json
import os
from pathlib import Path
import secrets
import shutil
import subprocess
import time
import uuid

HERE = Path(__file__).resolve().parent
MEMBERS = ('M1', 'M2', 'M3')
MODES = ('off', 'device', 'session', 'full')
LEGACY = Path('/Users/ceng/Downloads/CPA-sub2api-multimode-20261130.KhPYHp/sub')
SUB = Path('/Users/ceng/Downloads/sub2api-0.2.26/backend')
FLAVOR = 'alpine:3.21'


def sha(path):
    with path.open('rb') as file:
        return hashlib.file_digest(file, 'sha256').hexdigest() if hasattr(hashlib, 'file_digest') else hashlib.sha256(file.read()).hexdigest()


def docker(*args, data=None):
    run = subprocess.run(['docker', *map(str, args)], input=data, text=True, capture_output=True)
    if run.returncode:
        raise RuntimeError(f'docker {args[0]}: {run.stderr[-600:]}')
    return run.stdout.strip()


def create(role, image, args, cmd):
    name = prefix + role
    common = ['--pull', 'never', '-d', '--name', name, '--label', 'cpa.convergence=' + prefix]
    network = 'none' if role == 'sink' else 'container:' + prefix + 'sink'
    cid = docker('run', *common, '--network', network, *args, image, *cmd)
    manifest = read('containers.json')
    manifest[role] = cid
    write('containers.json', manifest)
    return cid


def remove(role):
    m = read('containers.json')
    if cid := m.get(role):
        label = docker('inspect', '-f', '{{index .Config.Labels "cpa.convergence"}}', cid)
        assert label == prefix
        docker('rm', '-f', '-v', cid)
        del m[role]
        write('containers.json', m)


def read(name):
    return json.loads((lab/name).read_text())


def write(name, value):
    (lab/name).write_text(json.dumps(value, indent=2) + '\n')


def wait_tcp(port, host="127.0.0.1"):
    code = '''import socket,sys,time
for i in range(180):
 try:
  socket.create_connection((sys.argv[2], int(sys.argv[1])), .5).close()
  break
 except OSError: time.sleep(.25)
else: raise RuntimeError("timeout waiting for listener")'''
    docker('exec', prefix+'sink', 'python', '-c', code, port, host)


def start():
    assert not (lab/'containers.json').exists()
    write('containers.json', {})
    write('prefix.json', prefix)
    tokens = {}
    for label in MEMBERS:
        sub = 'synthetic-member-' + label
        claims = dict(sub=sub, exp=4070908800)
        claims['https://api.openai.com/auth'] = dict(chatgpt_account_id='synthetic-workspace',
                                                     chatgpt_user_id=sub, chatgpt_plan_type='team')
        token = '.'.join(base64.urlsafe_b64encode(json.dumps(v).encode()).decode().rstrip('=')
                         for v in ({'alg': 'none'}, claims)) + '.local-only'
        auth = {'type': 'codex', 'access_token': token, 'id_token': token,
                'account_id': 'synthetic-workspace', 'chatgpt_user_id': sub,
                'plan_type': 'team', 'expired': '2099-01-01T00:00:00Z'}
        d = lab/label
        d.mkdir()
        write(label+'/selected.json', auth)
        tokens[token] = label
        tokens[token + '-rotated'] = label
        tokens['synthetic-ambiguous-' + label] = label
    write('members.json', tokens)
    (lab/'cpa.key').write_text(secrets.token_urlsafe(32))
    subprocess.run(['openssl', 'req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-days', '2',
                    '-subj', '/CN=chatgpt.com', '-addext', 'subjectAltName=DNS:chatgpt.com,DNS:api.openai.com',
                    '-keyout', lab/'key.pem', '-out', lab/'cert.pem'], check=True, capture_output=True)
    create('sink', 'python:3.13-alpine', ['--add-host', 'chatgpt.com:127.0.0.1', '--add-host', 'api.openai.com:127.0.0.1',
                                          '-v', f'{HERE}/peer.py:/peer.py:ro',
                                          '-v', f'{lab}:/lab'], ['python', '-B', '/peer.py', 'sink'])
    wait_tcp(443)
    write('runtime.json', dict(network=docker('inspect', '-f', '{{.HostConfig.NetworkMode}}', prefix+'sink'),
                               source_peers_sha256=sha(HERE/'peer.py'), binaries=[]))


def run_cpa(server, phase, rules_only=False):
    for mode in (('session', 'full') if phase == 'baseline' else MODES):
        for member in (('M1',) if phase in ('baseline','baseline-main') else MEMBERS):
            for rules in ((False, True) if phase != 'baseline-main' and member == 'M1' and mode in ('session', 'full') else (False,)):
                if rules_only and not rules:
                    continue
                cfg = f"""config-version: 8
server:
  server-id: '{uuid.uuid4()}'
  host: '127.0.0.1'
  port: 8317
  discovery: {{enabled: false}}
  kv-store: {{disabled: true}}
management: {{disable-control-panel: true, disable-auto-update-panel: true}}
access:
  api-keys: ['{(lab/'cpa.key').read_text()}']
oauth:
  auth-dir: '/auth'
  providers:
    codex:
      device-fingerprint-mode: '{mode}'
"""
                if rules:
                    cfg += """requests:
  payload:
    default:
      - models: [{name: '*', protocol: 'codex'}]
        params: {client_metadata.thread_id: 'admin-default', audit_absent: 'admin-default'}
    override:
      - models: [{name: '*', protocol: 'codex'}]
        params: {client_metadata.session_id: 'admin-override'}
    filter:
      - models: [{name: '*', protocol: 'codex'}]
        params: ['client_metadata.x-codex-window-id']
"""
                (lab/'cpa.yaml').write_text(cfg)
                auth_dir = lab/member
                if rules:
                    auth_dir = lab/'rule-auth'
                    auth_dir.mkdir(exist_ok=True)
                    auth = read(member+'/selected.json')
                    auth['headers'] = {'X-Codex-Window-Id': 'admin-header-window'}
                    (auth_dir/'selected.json').write_text(json.dumps(auth))
                cid = create('cpa', FLAVOR,
                             ['--read-only', '--tmpfs', '/tmp', '-v', f'{server}:/cpa:ro',
                              '-v', f'{lab}/cpa.yaml:/test.yaml:ro', '-v', f'{auth_dir}:/auth:ro',
                              '-e', 'SSL_CERT_FILE=/local.pem', '-v', f'{lab}/cert.pem:/local.pem:ro'],
                             ['/cpa', '--config', '/test.yaml', '--local-model'])
                try:
                    wait_tcp(8317)
                    record_binary(cid, '/cpa', server, phase, mode, member, rules)
                    if rules:
                        cases = ['rules','rules-absent']
                    elif phase == 'baseline':
                        cases = ['conflict']
                    else:
                        cases = ['main']
                        if member == 'M1' and phase != 'baseline-main':
                            cases += ['conflict', 'json', 'compact', 'edge-bad', 'edge-array', 'edge-object', 'edge-empty']
                    docker('exec', prefix+'sink', 'python', '-B', '/peer.py', 'client', phase, mode, member, *cases)
                finally:
                    remove('cpa')
                print(phase, mode, member, cases, flush=True)


def record_binary(cid, path, binary, phase, mode=None, member=None, rules=False):
    manifest = read('runtime.json')
    runtime_sha = docker('exec', cid, 'sha256sum', '/proc/1/exe').split()[0]
    assert runtime_sha == sha(binary)
    manifest['binaries'].append(dict(phase=phase, mode=mode, member=member, admin=rules, process_sha256=runtime_sha,
                                     executable=path, container_id=cid,
                                     image_id=docker('inspect', '-f', '{{.Image}}', cid)))
    write('runtime.json', manifest)


def sub_fixture(*args, group=None, payload=None):
    settings = ['--env-file', str(lab/'app.env')]
    if group:
        settings += ['-e', f'FIXTURE_GROUP={group}']
    return docker('run', '-i', '--pull', 'never', '--rm', '--network', 'container:'+prefix+'sink', *settings,
                  '-v', f'{LEGACY}/labfixture:/fixture:ro', FLAVOR, '/fixture', *args,
                  data=json.dumps(payload) if payload else None)


def sql(q):
    return docker('exec', '-i', prefix+'db', 'psql', '-U', 'sub2api', '-d', 'sub2api',
                  '-At', '-v', 'ON_ERROR_STOP=1', data=q)


def run_sub():
    manifest = LEGACY/'source-manifest.sha256'
    assert sha(manifest) == '0c204d9cc46fe60a654b1cbfa03f541f6c58cef16bca39cd8b141a343372b0d9'
    subprocess.run(['shasum', '-c', '--quiet', manifest], cwd=SUB, check=True)
    binary = LEGACY/'sub2api'
    assert sha(binary) == 'bfb9d032672db0ec91bcf5d05ae03accaa8c10818b5b7e536c552d0fe3a393af'
    assert sha(LEGACY/'labfixture') == 'a9942dae471942a7edba9192e7a4dc79e2fef32ba6eb6ade9a95cd85087db3db'
    pw = secrets.token_urlsafe(28)
    (lab/'db.env').write_text(f'POSTGRES_USER=sub2api\nPOSTGRES_DB=sub2api\nPOSTGRES_PASSWORD={pw}\n')
    create('db', 'postgres:18-alpine', ['--env-file', lab/'db.env', '--tmpfs', '/var/lib/postgresql'], [])
    create('redis', 'redis:8-alpine', [], ['redis-server', '--save', '', '--appendonly', 'no'])
    for _ in range(120):
        try:
            assert sql('SELECT 1') == '1'
            break
        except (RuntimeError, AssertionError):
            time.sleep(.3)
    else:
        raise RuntimeError('postgres unavailable')
    password = secrets.token_urlsafe(28)
    env = dict(AUTO_SETUP='true', SERVER_HOST='127.0.0.1', SERVER_PORT='8080', RUN_MODE='standard',
               DATABASE_HOST='127.0.0.1', DATABASE_PORT='5432', DATABASE_USER='sub2api', DATABASE_PASSWORD=pw,
               DATABASE_DBNAME='sub2api', DATABASE_SSLMODE='disable', REDIS_HOST='127.0.0.1', REDIS_PORT='6379',
               ADMIN_EMAIL='synthetic-admin@example.test', ADMIN_PASSWORD=password, JWT_SECRET=secrets.token_hex(32),
               TOKEN_REFRESH_ENABLED='false', GATEWAY_OPENAI_WS_FORCE_HTTP='true', DATA_DIR='/app/data',
               SSL_CERT_FILE='/local.pem', TZ='UTC')
    (lab/'app.env').write_text(''.join(k+'='+str(v)+'\n' for k,v in env.items()))
    cid = create('sub', FLAVOR, ['--env-file', lab/'app.env', '--tmpfs', '/app/data',
                                '-v', f'{binary}:/app/server:ro', '-v', f'{SUB}/resources:/app/resources:ro',
                                '-v', f'{lab}/cert.pem:/local.pem:ro'], ['/app/server'])
    wait_tcp(8080)
    record_binary(cid, '/app/server', binary, 'sub')
    sql("UPDATE users SET balance=100000 WHERE role='admin' AND deleted_at IS NULL")
    groupids = {}
    for member in MEMBERS:
        gid = sql("INSERT INTO groups(name,platform,status,is_exclusive,subscription_type,rate_multiplier) "
                  f"VALUES('lab-{member}','openai','active',false,'standard',1) RETURNING id").splitlines()[0]
        auth = read(member+'/selected.json')
        creds = dict(access_token=auth['access_token'], id_token=auth['id_token'],
                     chatgpt_account_id=auth['account_id'], chatgpt_user_id=auth['chatgpt_user_id'],
                     plan_type=auth['plan_type'], expires_at=auth['expired'])
        extra = dict(codex_fingerprint_mode='device', openai_oauth_responses_websockets_v2_mode='off',
                     openai_oauth_responses_websockets_v2_enabled=False, openai_long_context_billing_enabled=False)
        payload = {'accounts': [dict(name=member, platform='openai', type='oauth', credentials=creds,
                                     extra=extra, concurrency=10, priority=1)]}
        sub_fixture('init', group=gid, payload=payload)
        groupids[member] = int(gid)
    write('groups.json', groupids)
    key_setup = """import json,urllib.request
from pathlib import Path
p=Path('/lab')
def api(path,body,token=None):
 h={'Content-Type':'application/json'}
 if token: h['Authorization']='Bearer '+token
 r=urllib.request.Request('http://127.0.0.1:8080/api/v1/'+path,data=json.dumps(body).encode(),headers=h)
 return json.load(urllib.request.urlopen(r,timeout=10))['data']
env=dict(line.split('=',1) for line in (p/'app.env').read_text().splitlines())
admin=api('auth/login',dict(email=env['ADMIN_EMAIL'],password=env['ADMIN_PASSWORD']))['access_token']
for label,gid in json.loads((p/'groups.json').read_text()).items():
 (p/(label+'.key')).write_text(api('keys',dict(name=label,group_id=gid),admin)['key'])"""
    docker('exec', prefix+'sink', 'python', '-c', key_setup)
    ids = sql('SELECT id FROM accounts WHERE deleted_at IS NULL ORDER BY name').splitlines()
    assert len(ids) == len(MEMBERS)
    for mode in MODES:
        sub_fixture('mode', mode, *ids)
        for _ in range(180):
            confirmed = [docker('exec', prefix+'redis', 'redis-cli', '--raw', 'GET', 'sched:meta:'+acc) for acc in ids]
            if all(s and json.loads(s).get('Extra',{}).get('codex_fingerprint_mode') == mode for s in confirmed):
                break
            time.sleep(.25)
        else:
            raise RuntimeError('scheduler mode timeout '+mode)
        for member in MEMBERS:
            cases = ['main']
            if member == 'M1':
                cases += ['json','compact','conflict','edge-bad','edge-array','edge-empty','edge-object']
            docker('exec', prefix+'sink', 'python', '-B', '/peer.py', 'client', 'sub', mode, member, *cases)
            print('sub', mode, member, cases, flush=True)


def run_sub_ws():
    import websocket
    ws_src = LEGACY.parent/'scripts/ws_receiver.py'
    ws_package = Path(websocket.__file__).resolve().parent
    opts = ['-v', f'{HERE}:/probe:ro', '-v', f'{ws_src}:/probe_external/ws_receiver.py:ro',
            '-v', f'{ws_package}:/probe_external/websocket:ro', '-v', f'{lab}:/lab',
            '-e', 'PYTHONPATH=/probe:/probe_external']
    create('ws-sink', 'python:3.13-alpine', opts, ['python','-B','/probe/ws_peer.py','server'])
    wait_tcp(443,'127.0.0.2')
    (lab/'ws-hosts').write_text('127.0.0.1 localhost\n127.0.0.2 chatgpt.com\n')
    ws_env = dict(line.split('=',1) for line in (lab/'app.env').read_text().splitlines())
    ws_env.update(SERVER_PORT='8081',GATEWAY_OPENAI_WS_FORCE_HTTP='false',GATEWAY_OPENAI_WS_ENABLED='true',
                  GATEWAY_OPENAI_WS_OAUTH_ENABLED='true', GATEWAY_OPENAI_WS_MODE_ROUTER_V2_ENABLED='true',
                  GATEWAY_OPENAI_WS_RESPONSES_WEBSOCKETS_V2='true',GATEWAY_OPENAI_WS_INGRESS_MODE_DEFAULT='ctx_pool')
    (lab/'ws.env').write_text(''.join(k+'='+v+'\n' for k,v in ws_env.items()))
    binary = LEGACY/'sub2api'
    cid = create('sub-ws', FLAVOR,['--env-file', lab/'ws.env', '--tmpfs', '/app/data',
                                  '-v', f'{lab}/ws-hosts:/etc/hosts:ro', '-v', f'{binary}:/app/server:ro',
                                  '-v', f'{SUB}/resources:/app/resources:ro', '-v', f'{lab}/cert.pem:/local.pem:ro'],
                 ['/app/server'])
    wait_tcp(8081)
    record_binary(cid,'/app/server',binary,'sub-ws')
    sub_fixture('transport','websocket')
    for mode in MODES:
        sub_fixture('mode', mode, '1')
        for _ in range(120):
            meta = json.loads(docker('exec',prefix+'redis','redis-cli','--raw','GET','sched:meta:1'))
            if (meta['Extra'].get('openai_oauth_responses_websockets_v2_mode')=='ctx_pool'
                    and meta['Extra'].get('codex_fingerprint_mode') == mode):
                break
            time.sleep(.25)
        else:
            raise RuntimeError('WS scheduler timeout')
        docker('exec',prefix+'ws-sink','python','-B','/probe/ws_peer.py','client',mode)
        print('sub', mode, 'public WSv2 and public HTTP with WS account enabled', flush=True)

if __name__ == '__main__':
    os.umask(0o077)
    parser = argparse.ArgumentParser()
    parser.add_argument('phase', choices=['start','baseline','baseline-main','cpa','sub','sub-ws','stop','export'])
    parser.add_argument('directory', type=Path)
    parser.add_argument('binary_or_output', type=Path, nargs='?')
    args = parser.parse_args()
    lab = args.directory.resolve()
    lab.mkdir(exist_ok=True)
    prefix = 'convergence-'+secrets.token_hex(4)+'-' if args.phase=='start' else read('prefix.json')
    if args.phase == 'start':
        start()
    elif args.phase == 'stop':
        for role in reversed(list(read('containers.json'))):
            remove(role)
    elif args.phase in ('baseline','baseline-main','cpa'):
        run_cpa(args.binary_or_output.resolve(), args.phase)
    elif args.phase == 'sub':
        run_sub()
    elif args.phase == 'sub-ws':
        run_sub_ws()
    elif args.phase == 'export':
        out = args.binary_or_output.resolve()
        out.mkdir(exist_ok=True)
        for path in [*lab.glob('*.jsonl.gz'), lab/'runtime.json']:
            shutil.copyfile(path, out/path.name)
