"""Public Chat Completions -> Codex conversation/cache separation probe."""
import argparse
import gzip
import json
from pathlib import Path
import sys
import uuid

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / 'convergence' / 'matrix'))
import deploy

CLIENT = r'''
import gzip,http.client,json,sys
from pathlib import Path
lab=Path('/lab')
phase=sys.argv[1]
key=(lab/'cpa.key').read_text().strip()
with gzip.open(lab/(phase+'-chat.jsonl.gz'),'wt') as out:
 for variant in ['conversation','duplicate-cache','user-conversation']:
  for stream in [False,True]:
   history=[]
   case='chat-'+('stream' if stream else 'json')+('' if variant=='conversation' else '-'+variant)
   for turn in range(1,4):
    text=f'LAB/{case}/1/{turn}'
    history.append({'role':'user','content':text})
    body={'model':'gpt-6.2-sol','messages':history,'prompt_cache_key':f'cache-{turn}','stream':stream}
    if variant=='user-conversation':
     body.update(conversation_id='shared-original-conversation',metadata={'user_id':f'unrelated-user-{turn}'})
    else:
     body['conversation']={'id':'shared-original-conversation'}
    headers={'Content-Type':'application/json','User-Agent':'codex_cli_rs/0.146.0','X-Client-Request-Id':f'{case}-request-{turn}','Authorization':'Bearer '+key}
    conn=http.client.HTTPConnection('127.0.0.1',8317,timeout=60)
    raw=json.dumps(body,separators=(',',':'))
    if variant=='duplicate-cache':
     raw=raw[:-1]+',"prompt_cache_key":"shadow-'+str(turn)+'"}'
    conn.request('POST','/v1/chat/completions',raw,headers)
    res=conn.getresponse(); data=res.read(); conn.close()
    assert res.status==200,(res.status,data[:300])
    if stream:
     events=[json.loads(l[5:]) for l in data.splitlines() if l.startswith(b'data:') and l[5:].strip().startswith(b'{')]
     receipt=''.join(c.get('delta',{}).get('content','') for e in events for c in e.get('choices',[]))
     completed=sum(c.get('finish_reason') is not None for e in events for c in e.get('choices',[]))
     final={'events':events,'done':data.count(b'[DONE]')}
     assert final['done']==1
    else:
     final=json.loads(data); receipt=final['choices'][0]['message']['content']; completed=sum(c.get('finish_reason') is not None for c in final['choices'])
    row=json.loads((lab/'latest.json').read_text())
    assert row['receipt']==receipt and row['history_ok'] and completed==1
    history.append({'role':'assistant','content':receipt})
    row.update(phase=phase,case=case,variant=variant,turn=turn,input_raw=raw,input_headers={k:v for k,v in headers.items() if k!='Authorization'},final=final,completed_count=completed,http_status=res.status)
    out.write(json.dumps(row)+'\n')
'''


def main():
    p=argparse.ArgumentParser()
    p.add_argument('phase',choices=['baseline','candidate'])
    p.add_argument('lab',type=Path)
    p.add_argument('binary',type=Path)
    a=p.parse_args()
    deploy.lab=a.lab.resolve(); deploy.prefix=deploy.read('prefix.json')
    (deploy.lab/'chat.yaml').write_text(f'''config-version: 8
server:
  server-id: '{uuid.uuid4()}'
  host: '127.0.0.1'
  port: 8317
  discovery: {{enabled: false}}
  kv-store: {{disabled: true}}
management: {{disable-control-panel: true, disable-auto-update-panel: true}}
access:
  api-keys: ['{(deploy.lab/'cpa.key').read_text()}']
oauth:
  auth-dir: '/auth'
  providers:
    codex:
      device-fingerprint-mode: 'session'
''')
    cid=deploy.create('cpa',deploy.FLAVOR,['--read-only','--tmpfs','/tmp','-v',f'{a.binary.resolve()}:/cpa:ro','-v',f'{deploy.lab}/chat.yaml:/test.yaml:ro','-v',f'{deploy.lab}/M1:/auth:ro','-e','SSL_CERT_FILE=/local.pem','-v',f'{deploy.lab}/cert.pem:/local.pem:ro'],['/cpa','--config','/test.yaml','--local-model'])
    try:
        deploy.wait_tcp(8317)
        deploy.record_binary(cid,'/cpa',a.binary.resolve(),a.phase+'-chat','session','M1')
        deploy.docker('exec','-i',deploy.prefix+'sink','python','-',a.phase,data=CLIENT)
    finally:
        deploy.remove('cpa')
    rows=[json.loads(line) for line in gzip.open(deploy.lab/(a.phase+'-chat.jsonl.gz'),'rt')]
    summary={}
    for case in sorted({r['case'] for r in rows}):
        rr=[r for r in rows if r['case']==case]
        threads=[dict(r['headers']).get('thread-id') for r in rr]
        caches=[json.loads(r['raw']).get('prompt_cache_key') for r in rr]
        request_ids=[dict(r['headers']).get('x-client-request-id') for r in rr]
        assert request_ids==[r['input_headers']['X-Client-Request-Id'] for r in rr]
        summary[case]={'threads':threads,'unique_threads':len(set(threads)),'cache_keys':caches,'request_ids':request_ids,'rounds':len(rr)}
        if 'duplicate-cache' not in case:
            assert caches==['cache-1','cache-2','cache-3']
        if a.phase=='candidate':
            assert len(set(threads))==1 and threads[0]
    (deploy.lab/(a.phase+'-chat-summary.json')).write_text(json.dumps(summary,indent=2)+'\n')
    print(json.dumps(summary,indent=2))


if __name__=='__main__': main()
