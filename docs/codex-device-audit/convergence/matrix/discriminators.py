"""Exercise real file OAuth selection, caller scopes, token rotation and hot reload via public HTTP."""
import argparse
import gzip
import http.client
import json
import os
from pathlib import Path
import secrets
import sys
import time
import uuid

from peer import LAB, INSTALL, TURN, WINDOW, enc, headers_body
from analyze import fields
import deploy

INSTALL_ID = '7d0cdb90-1a57-40a7-b89d-2f23f4c42fe8'


def send(label, caller):
    h,b = headers_body(1,1,[{'role':'user','content':[{'type':'input_text','text':'LAB/profiles/1/1'}]}], 'conflict')
    key = (LAB/f'key-{caller}').read_text()
    if label.startswith('siwc'):
        h['User-Agent']='synthetic-responses-client/1'
    if label == 'siwc-omitted':
        b.pop('client_metadata')
        for k in (TURN,INSTALL,WINDOW,'thread-id'):
            h.pop(k,None)
    headers = list(h.items())
    cm = b.get('client_metadata', {})
    if label in ('root-body-turn','root-dash','root-underscore'):
        del cm['session_id']
        tm=json.loads(cm[TURN])
        if label=='root-body-turn':
            tm['session_id']='original-body-root'
        else:
            del tm['session_id']
            headers=[(k,v) for k,v in headers if k.lower() not in ('session_id','session-id')]
            headers.append(('session_id','unused-underscore' if label=='root-dash' else 'original-body-root'))
            if label=='root-dash':
                headers.extend([('session-id','original-body-root'),('Session-Id','unused-second-value')])
        cm[TURN]=enc(tm)
    if label in ('root-B','root-child'):
        if label=='root-B':
            cm['session_id'] += '-B'
        cm['thread_id'] = 'child-thread'
        headers += [('X-Codex-Parent-Thread-Id', 'incoming-parent')]
    if label in ('long-A','long-B'):
        cm['session_id'] = 'x'*512+label[-1]
    if label.startswith('anonymous') or label=='thread-fallback':
        h = {k:v for k,v in headers if k.lower() not in ('session_id','session-id','thread-id','conversation_id',WINDOW,TURN)}
        headers = list(h.items())
        if label=='thread-fallback':
            headers.append(('thread-id','original-body-root'))
        b.pop('client_metadata')
        b.pop('prompt_cache_key')
    if label == 'duplicate':
        headers += [('session-id','second-dash'),('session_id','second-underscore'),
                    ('X-Codex-Turn-Metadata',enc({'session_id':'duplicate-turn','opaque':9007199254740993123}))]
    payload = enc(b).encode()
    conn = http.client.HTTPConnection('127.0.0.1',8318,timeout=60)
    conn.putrequest('POST','/v1/responses')
    conn.putheader('Authorization','Bearer '+key)
    conn.putheader('Content-Length',len(payload))
    for k,v in headers:
        conn.putheader(k,v)
    conn.endheaders(payload)
    r=conn.getresponse()
    data=r.read()
    conn.close()
    events=[json.loads(l[5:]) for l in data.splitlines() if l.startswith(b'data:') and l[5:].strip().startswith(b'{')]
    completed=[e['response'] for e in events if e['type']=='response.completed']
    if r.status !=200 or len(completed)!=1:
        return dict(label=label,caller=caller,http_status=r.status,completed=len(completed))
    row=json.loads((LAB/'latest.json').read_text())
    assert completed[0]['id']==row['response_id'] and completed[0]['output'][0]['content'][0]['text']==row['receipt']
    row.update(input_headers=headers, input_raw=payload.decode(), final=completed[0],
               label=label,caller=caller,http_status=r.status)
    return row


def main(server, lab, storage):
    deploy.lab=lab
    deploy.prefix=deploy.read('prefix.json')
    sec=lab/'auth-live'
    sec.mkdir()
    keys = [secrets.token_urlsafe(30) for _ in range(2)]
    for idx,key in enumerate(keys):
        (lab/f'key-{idx}').write_text(key)
    session_id=str(uuid.uuid4())
    active=lab/'live-config'
    active.mkdir()
    cfg=active/'config.yaml'
    phases=[]
    cid=None
    def config(mode):
        text=f"""config-version: 8
server:
  server-id: '{session_id}'
  host: '127.0.0.1'
  port: 8318
  discovery: {{enabled: false}}
  kv-store: {{disabled: true}}
management: {{disable-control-panel: true, disable-auto-update-panel: true}}
access:
  api-keys: {json.dumps(keys)}
oauth:
  auth-dir: '/test/auth'
  providers:
    codex:
      device-fingerprint-mode: '{mode}'
"""
        tmp=active/'next'
        tmp.write_text(text)
        tmp.replace(cfg)
        if cid and storage == 'tmpfs':
            deploy.docker('exec','-i',cid,'sh','-ec',
                          'cat >/test/config/next && mv /test/config/next /test/config/config.yaml', data=text)
    def withdraw(filename):
        (sec/filename).unlink()
        if cid and storage == 'tmpfs':
            deploy.docker('exec',cid,'rm','/test/auth/'+filename)

    def install(member='M1', filename='selected.json', rotate=False, ambiguous=False, **extra):
        auth=deploy.read(member+'/selected.json')
        if rotate:
            auth['access_token'] += '-rotated'
        if ambiguous:
            auth.pop('id_token')
            auth.pop('chatgpt_user_id')
            auth['access_token']='synthetic-ambiguous-'+member
        auth['codex_installation_id']=INSTALL_ID
        auth.update(extra)
        for old in sec.glob('*.json'):
            if old.name!=filename:
                withdraw(old.name)
        tmp=sec/'replacement.tmp'
        tmp.write_text(enc(auth))
        tmp.replace(sec/filename)
        if cid and storage == 'tmpfs':
            deploy.docker('exec','-i',cid,'sh','-ec',
                          'cat >/test/auth/replacement.tmp && mv /test/auth/replacement.tmp "$1"',
                          'sh','/test/auth/'+filename, data=enc(auth))
    def request(phase,label='same-root',caller=0):
        raw=deploy.docker('exec', deploy.prefix+'boundary', 'python','-B','/probe/discriminators.py','send',label,caller)
        r=json.loads(raw)
        r['phase']=phase
        return r
    def wait(phase,predicate, label='same-root'):
        start=time.monotonic()
        for i in range(70):
            r=request(phase,label)
            if predicate(r):
                r['elapsed_since_update_ms']=round(1000*(time.monotonic()-start))
                r['probe_attempts']=i+1
                phases.append(r)
                return r
            time.sleep(.1)
        raise RuntimeError((phase, i, r.get('http_status'),fields(r) if 'raw' in r else None))
    def stop(role):
        deploy.remove(role)

    install()
    config('off')
    mounts=['--read-only','--tmpfs','/tmp','-v',f'{server}:/cpa:ro',
            '-v',f'{lab}/cert.pem:/test/cert.pem:ro','-e','SSL_CERT_FILE=/test/cert.pem']
    cmd=['/cpa','--config','/test/config/config.yaml','--local-model']
    if storage == 'tmpfs':
        mounts+=['--tmpfs','/test/auth','--tmpfs','/test/config',
                 '-v',f'{sec}:/seed-auth:ro','-v',f'{active}:/seed-config:ro']
        cmd=['sh','-ec','cp /seed-auth/selected.json /test/auth/selected.json && cp /seed-config/config.yaml /test/config/config.yaml && exec "$@"','sh',*cmd]
    else:
        mounts+=['-v',f'{sec}:/test/auth:ro','-v',f'{active}:/test/config:ro']
    cid=deploy.create('probe-cpa',deploy.FLAVOR,mounts,cmd)
    deploy.create('boundary','python:3.13-alpine',['-v',f'{deploy.HERE}:/probe:ro','-v',f'{lab}:/lab'],['sleep','infinity'])
    def wire(r): return fields(r) if r['http_status']==200 else {}
    try:
        deploy.wait_tcp(8318)
        deploy.record_binary(cid,'/cpa',server,'discriminators')
        off=wait('initial-off',lambda r:r['http_status']==200)
        outf=wire(off)
        config('session')
        session=wait('global-session',lambda r:wire(r).get('head_install')==INSTALL_ID)
        sf=wire(session)
        assert sf['session'] and sf['thread'] and sf['session']!=sf['thread']
        for label,caller in [('same-root',1),('root-child',0),('root-B',0),('long-A',0),('long-B',0),
                             ('duplicate',0),('root-body-turn',0),('root-dash',0),('root-underscore',0),('thread-fallback',0),('anonymous-a',0),('anonymous-b',0)]:
            phases.append(request('session-callers',label,caller))
        f={r['label']:wire(r) for r in phases if r['phase']=='session-callers'}
        assert all(v['session']==sf['session'] for v in f.values())
        assert f['same-root']['thread']!=sf['thread'] and f['root-B']['thread']!=sf['thread']
        assert f['root-child']['thread']==sf['thread'] and f['duplicate']['thread']==sf['thread']
        assert all(f[label]['thread']==sf['thread'] for label in ('root-body-turn','root-dash','root-underscore'))
        duplicate=next(r for r in phases if r['label']=='duplicate')
        header_turns=[json.loads(v) for k,v in duplicate['headers'] if k==TURN]
        assert len(header_turns)==2 and all(t['thread_id']==sf['thread'] for t in header_turns)
        assert header_turns[1]['opaque']==9007199254740993123
        assert f['long-A']['thread']!=f['long-B']['thread']
        assert f['thread-fallback']['thread']!=sf['thread']
        assert f['anonymous-a']['thread']!=f['anonymous-b']['thread']
        config('full')
        full=wait('global-full',lambda r:bool(wire(r)) and wire(r)['thread']==sf['session'])
        assert wire(full)['session']==sf['session']
        other=request('full-other-key','root-B',1)
        phases.append(other)
        assert wire(other)['session']==wire(other)['thread']==sf['session']
        install('M2',filename='different.json')
        moved=wait('member-switch',lambda r:r.get('member')=='M2')
        mf=wire(moved)
        assert mf['head_install']==sf['head_install']==INSTALL_ID and mf['session']!=sf['session']
        # Attest rotation and filename changes via atomic revocation followed by a fresh readiness check.
        withdraw('different.json')
        wait('withdrawn',lambda r:r['http_status']!=200)
        install('M1',filename='new-name.json',rotate=True)
        renewed=wait('renamed-and-refreshed',lambda r:r.get('member')=='M1' and r.get('credential_variant')=='rotated')
        assert wire(renewed)['session']==wire(renewed)['thread']==sf['session']
        install('M1',filename='new-name.json',codex_device_fingerprint='off')
        wait('file-off',lambda r:wire(r).get('session')==outf['session'])
        config('off')
        install('M1',filename='new-name.json',codex_device_fingerprint='session')
        wait('file-session',lambda r:wire(r).get('thread')==sf['thread'])
        install('M1',filename='new-name.json',codex_device_fingerprint='bad-mode')
        wait('file-invalid',lambda r:wire(r).get('session')==outf['session'])
        install('M1',filename='new-name.json')
        config('device')
        device=wait('device',lambda r:wire(r).get('head_install')==INSTALL_ID)
        config('session')
        install('M1',filename='new-name.json',ambiguous=True)
        anonymous=wait('unidentified-workspace-member',lambda r:wire(r).get('head_install')==INSTALL_ID
                        and r.get('credential_variant')=='ambiguous' and wire(r).get('session')==wire(device).get('session'))
        # Remove and recreate the same filename to exercise the cold identity fence too.
        withdraw('new-name.json')
        wait('withdrawn-again',lambda r:r['http_status']!=200)
        install('M2',filename='new-name.json',ambiguous=True)
        second=wait('unidentified-second-member',lambda r:r.get('member')=='M2' and r.get('credential_variant')=='ambiguous')
        assert wire(second)['session']==wire(anonymous)['session']==outf['session']
        nested = deploy.read('M2/selected.json')
        siwc = dict(access_token=nested['access_token'], id_token=nested['id_token'],
                    expired='2099-01-01T00:00:00Z', device_id='fb51e477-442b-4ff2-b917-722724e80cda')
        config('full')
        install('M1', filename='new-name.json', use_siwc=True, siwc=siwc)
        wait('outer-when-codex-ua',lambda r:r.get('member')=='M1' and wire(r)['thread']==sf['session'])
        nested_row = wait('selected-inner-credential',lambda r:r.get('member')=='M2' and r['path']=='/v1/responses',label='siwc')
        assert wire(nested_row)['flat_session']==mf['session'] and wire(nested_row)['flat_thread']==mf['session']
        assert wire(nested_row)['flat_install']==siwc['device_id'] and wire(nested_row)['head_install'] is None
        omitted = request('siwc-omissions','siwc-omitted')
        phases.append(omitted)
        assert omitted['member']=='M2' and all(wire(omitted)[k] is None for k in ('head_install','flat_install','ht_install','bt_install','ht_session','bt_session','thread','window'))
        install('M1', filename='new-name.json',disabled=True)
        wait('disabled-auth',lambda r:r['http_status']!=200)
        install('M1', filename='new-name.json')
        config('off')
        wait('rollback-off',lambda r:wire(r).get('head_install')==outf['head_install'])
    finally:
        with gzip.open(lab/'boundaries.jsonl.gz','wt') as out:
            for r in phases:
                out.write(enc(r)+'\n')
        stop('boundary')
        stop('probe-cpa')

if __name__=='__main__':
    if sys.argv[1]=='send':
        print(enc(send(sys.argv[2],int(sys.argv[3]))))
    else:
        os.umask(0o077)
        ap=argparse.ArgumentParser()
        ap.add_argument('server',type=Path)
        ap.add_argument('lab',type=Path)
        ap.add_argument('--storage',choices=['tmpfs','host-bind'],default='tmpfs')
        args=ap.parse_args()
        main(args.server.resolve(),args.lab.resolve(),args.storage)
