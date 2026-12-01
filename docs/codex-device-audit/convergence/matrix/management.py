"""Exercise the actual v8 management editor API with conditional YAML saves."""
import gzip
import hashlib
import http.client
import json
import os
from pathlib import Path
import re
import secrets
import sys
import time
import uuid

from analyze import fields
import deploy
from discriminators import send
from peer import LAB, enc

PORT = 8318
YAML = '/v8/management/config.yaml'
FIELD = '/v8/management/config/oauth/providers/codex/device-fingerprint-mode'


def check_editor():
    key = (LAB/'management.key').read_text().strip()
    history=[]
    modes = 'X-CPA-Codex-Fingerprint-Modes'

    def request(label, method='GET', path=YAML, auth=key, body=None, tag=None, expected=200):
        conn=http.client.HTTPConnection('127.0.0.1',PORT,timeout=60)
        hdr={}
        if auth:
            hdr['Authorization']='Bearer '+auth
        if body is not None:
            hdr['Content-Type'] = 'application/yaml' if path==YAML else 'application/json'
        if tag:
            hdr['If-Match']=tag
        conn.request(method,path,body,hdr)
        r=conn.getresponse()
        data=r.read()
        conn.close()
        rec=dict(label=label,method=method,path=path,status=r.status,etag=r.getheader('ETag'),
                 sent_if_match=tag,capabilities=r.getheader(modes),storage_sha256=hashlib.sha256((LAB/'manager-data/config.yaml').read_bytes()).hexdigest())
        history.append(rec)
        assert r.status==expected, (label,expected,r.status)
        if method=='GET' and path==YAML and r.status==200:
            assert rec['etag']=='"'+rec['storage_sha256']+'"' and r.getheader('Cache-Control')=='no-store'
            assert rec['capabilities']=='off,device,session,full'
        if r.status in (401,403):
            assert not rec['capabilities'] and not rec['etag']
        return data,rec['etag']

    def wire(label, predicate):
        for i in range(100):
            r=send(label,0)
            if r['http_status']==200 and predicate(fields(r)):
                history.append(dict(label=label, received=r,probe_attempts=i+1))
                return fields(r)
            time.sleep(.05)
        raise RuntimeError(label+' receiving mode timeout')

    try:
        request('unauthenticated', auth=None,expected=401)
        request('wrong-management-key',auth='unrelated-local-management',expected=401)
        request('access-key-as-management',auth=(LAB/'key-0').read_text(),expected=401)
        doc, initial = request('historical-read')
        assert b'HISTORIC' in doc
        wire('historical-effective-off',lambda f:f['head_install'] is None)
        request('unrelated-edit',method='PUT',path='/v8/management/config/management/disable-auto-update-panel',body=b'true',tag=initial)
        doc, tag = request('historical-preserved')
        assert b'HISTORIC' in doc
        mode= 'HISTORIC'
        session_id=None
        for next_mode in ('off','session','off','device','full'):
            pattern=rb'(device-fingerprint-mode:\s*)[\x22\x27]?'+mode.encode()+rb'[\x22\x27]?'
            new, replaced=re.subn(pattern, lambda m:m.group(1)+b'"'+next_mode.encode()+b'"',doc)
            assert replaced==1
            request('save-'+next_mode, method='PUT',body=new,tag=tag)
            old=tag
            doc,tag=request('read-'+next_mode)
            assert old!=tag and next_mode.encode() in doc
            field_value, observed=request('field-'+next_mode, path=FIELD)
            assert json.loads(field_value)==next_mode and observed==tag
            request('stale-write-'+next_mode,method='PUT',path=FIELD,body=b'"device"',tag=old,expected=412)
            request('invalid-new-'+next_mode,method='PUT',path=FIELD,body=b'"unknown-new"',tag=tag,expected=422)
            unchanged,new_tag=request('rejection-preserved-'+next_mode)
            assert unchanged==doc and new_tag==tag
            if next_mode=='off':
                wire('wire-'+next_mode,lambda f:f['head_install'] is None)
            elif next_mode=='device':
                wire('wire-device',lambda f:bool(f['head_install']) and f['flat_session']=='original-body-root')
            elif next_mode=='session':
                session_id=wire('wire-session',lambda f:bool(f['head_install']) and f['session']==f['flat_session'] and f['thread']!=f['session'])['session']
            else:
                wire('wire-full',lambda f:f['session']==f['thread']==session_id)
            mode=next_mode
    finally:
        with gzip.open(LAB/'management.jsonl.gz','wt') as out:
            for r in history:
                out.write(enc(r)+'\n')


def setup(server, lab):
    deploy.lab=lab
    deploy.prefix=deploy.read('prefix.json')
    root=lab/'manager-data'
    root.mkdir(exist_ok=True)
    key=secrets.token_urlsafe(28)
    (lab/'management.key').write_text(key)
    (lab/'key-0').write_text((lab/'cpa.key').read_text())
    cfg=f"""config-version: 8
server:
  server-id: '{uuid.uuid4()}'
  discovery: {{enabled: false}}
  kv-store: {{disabled: true}}
  host: 127.0.0.1
  port: {PORT}
management: {{secret-key: '{key}', disable-control-panel: true, disable-auto-update-panel: false}}
access: {{api-keys: ['{(lab/'key-0').read_text()}']}}
oauth:
  auth-dir: /auth
  providers:
    codex:
      device-fingerprint-mode: 'HISTORIC'
"""
    (root/'config.yaml').write_text(cfg)
    cid=deploy.create('manager',deploy.FLAVOR,['--read-only','--tmpfs','/tmp','-v',f'{server}:/cpa:ro',
                      '-v',f'{lab}/M1:/auth:ro','-v',f'{root}:/cfg','-v',f'{lab}/cert.pem:/cert.pem:ro',
                      '-e','SSL_CERT_FILE=/cert.pem'],['/cpa','--config','/cfg/config.yaml','--local-model'])
    try:
        deploy.wait_tcp(PORT)
        deploy.record_binary(cid,'/cpa',server,'management')
        deploy.docker('run','--rm','--pull','never','--network','container:'+deploy.prefix+'sink',
                      '-v',f'{deploy.HERE}:/probe:ro','-v',f'{lab}:/lab','python:3.13-alpine',
                      'python','-B','/probe/management.py','client')
    finally:
        deploy.remove('manager')


if __name__=='__main__':
    if sys.argv[1]=='client':
        check_editor()
    else:
        os.umask(0o077)
        setup(Path(sys.argv[1]).resolve(),Path(sys.argv[2]).resolve())
