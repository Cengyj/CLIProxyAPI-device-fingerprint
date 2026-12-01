"""Package sanitized raw records, validation counts and the source/binary manifest."""
import argparse
import gzip
import hashlib
import io
import json
from pathlib import Path
import tarfile

import analyze

def put(archive, name, data):
    info=tarfile.TarInfo(name)
    info.size=len(data)
    info.mode=0o644
    archive.addfile(info,io.BytesIO(data))


if __name__=='__main__':
    ap=argparse.ArgumentParser()
    for k in ('lab','boundary_lab','build','output'):
        ap.add_argument(k,type=Path)
    ap.add_argument('--bind-lab',type=Path)
    args=ap.parse_args()
    args.output.mkdir(exist_ok=True)
    errs=analyze.check_main(args.lab,['cpa','sub'],args.output)
    if errs:
        raise SystemExit('\n'.join(errs))
    admin_counts = {'samples':0, 'body_session_override':0, 'header_window_override':0,
                   'body_window_filter':0,'absent_thread_default':0,'present_thread_preserved':0}
    for project in ('baseline','cpa'):
        for mode in ('session','full'):
            plain=analyze.rows(args.lab,project,mode,'M1','conflict')[0]
            pf=analyze.fields(plain)
            assert (pf['session']==pf['flat_session']==pf['ht_session']==pf['bt_session']) == (project=='cpa')
            assert json.loads(json.loads(plain['raw'])['client_metadata'][analyze.TURN])['large_counter']==9007199254740993123
            for case in ('rules','rules-absent'):
                r=analyze.rows(args.lab,project,mode,'M1',case)[0]
                f=analyze.fields(r)
                b=json.loads(r['raw'])
                assert b['audit_absent']=='admin-default' and f['flat_session']=='admin-override'
                assert f['session']!=f['flat_session'] and f['flat_window'] is None and f['window']=='admin-header-window'
                assert (f['flat_thread']=='admin-default') == (case=='rules-absent')
                if project=='cpa':
                    admin_counts['samples'] += 1
                    admin_counts['body_session_override'] += 1
                    admin_counts['header_window_override'] += 1
                    admin_counts['body_window_filter'] += 1
                    admin_counts['absent_thread_default' if case=='rules-absent' else 'present_thread_preserved'] += 1
    (args.output/'admin.json').write_text(json.dumps(admin_counts,indent=2)+'\n')
    baseline_comparison = {}
    for mode in analyze.MODES:
        before = analyze.rows(args.lab,'baseline-main',mode,'M1')
        after = analyze.rows(args.lab,'cpa',mode,'M1')
        assert len(before)==len(after)==100
        same = sum(analyze.all_fields(a)==analyze.all_fields(b) for a,b in zip(before,after))
        if mode in ('off','device'):
            assert same == 100
        f=[analyze.fields(r) for r in before]
        baseline_comparison[mode] = dict(identical_upstream_fields=same, rounds=100,
                                         input_pairs_equal=sum((a['input_raw'],a['input_headers'])==(b['input_raw'],b['input_headers']) for a,b in zip(before,after)),
                                         original_session_values=len({r['session'] for r in f}),
                                         original_thread_values=len({r['thread'] for r in f}),
                                         original_head_body_session_equal=sum(r['ht_session'] is not None and r['ht_session']==r['bt_session'] for r in f),
                                         original_head_body_thread_equal=sum(r['ht_thread'] is not None and r['ht_thread']==r['bt_thread'] for r in f))
        assert baseline_comparison[mode]['input_pairs_equal']==100
    (args.output/'starting-tree.json').write_text(json.dumps(baseline_comparison,indent=2)+'\n')
    records=sorted(args.lab.glob('*.jsonl.gz'))
    extra=args.boundary_lab/'boundaries.jsonl.gz'
    sensitive=[]
    for d in filter(None,(args.lab,args.boundary_lab,args.bind_lab)):
        sensitive.extend(p.read_bytes().strip() for p in [*d.glob('*.key'), *d.glob('key-*')]
                         if p.name!='key.pem')
        sensitive.extend(t.encode() for t in json.loads((d/'members.json').read_text()))
        sensitive.extend(line.split(b'=',1)[1] for f in d.glob('*.env') for line in f.read_bytes().splitlines()
                         if line.split(b'=',1)[0] in (b'ADMIN_PASSWORD',b'DATABASE_PASSWORD',b'JWT_SECRET'))
    out=args.output/'wire.tar.gz'
    with tarfile.open(out,'w:gz') as archive:
        for p in records+[extra]:
            content=gzip.decompress(p.read_bytes())
            if any(secret and secret in content for secret in sensitive):
                raise ValueError('credential in '+p.name)
            put(archive,'requests/'+p.name.removesuffix('.gz'),content)
        ws_transcript=(args.lab/'ws.jsonl').read_bytes()
        if any(secret and secret in ws_transcript for secret in sensitive):
            raise ValueError('credential in WS transcript')
        put(archive,'requests/sub-ws-sockets.jsonl',ws_transcript)
        runtime=json.loads((args.lab/'runtime.json').read_text())
        server_sha=json.loads((args.build/'build.json').read_text())['server']
        # A previous candidate may have been run before a final edit. Package only the
        # running binary matching the exported records, preserving the others outside the bundle.
        runtime['binaries']=[r for r in runtime['binaries'] if r['phase'] not in ('cpa','management') or r['process_sha256']==server_sha]
        assert len([r for r in runtime['binaries'] if r['phase']=='cpa'])>=12
        assert any(r['phase']=='management' for r in runtime['binaries'])
        boundary=json.loads((args.boundary_lab/'runtime.json').read_text())
        assert all(r['process_sha256']==server_sha for r in boundary['binaries'])
        for name, data in [('runtime.json',runtime),('boundary-runtime.json',boundary)]:
            put(archive,name,json.dumps(data,indent=2).encode())
        if args.bind_lab is not None:
            bind_runtime=json.loads((args.bind_lab/'runtime.json').read_text())
            assert [r['process_sha256'] for r in bind_runtime['binaries']]==[server_sha]
            transcript=gzip.decompress((args.bind_lab/'boundaries.jsonl.gz').read_bytes())
            if any(secret and secret in transcript for secret in sensitive):
                raise ValueError('credential in host-bind transcript')
            put(archive,'requests/host-bind-boundaries.jsonl',transcript)
            put(archive,'host-bind-runtime.json',json.dumps(bind_runtime,indent=2).encode())
        for name in ('build.json','source.sha256'):
            put(archive,name,(args.build/name).read_bytes())
        for f in sorted(Path(__file__).resolve().parent.glob('*.py')):
            put(archive,'probes/'+f.name+'.sha256',hashlib.sha256(f.read_bytes()).hexdigest().encode())
        historical=Path('/Users/ceng/Downloads/CPA-sub2api-multimode-20261130.KhPYHp')
        for p in [historical/'scripts/ws_receiver.py', historical/'sub/sub2api', historical/'sub/labfixture',
                  historical/'sub/source-manifest.sha256']:
            put(archive,'reference/'+p.name+'.sha256',hashlib.sha256(p.read_bytes()).hexdigest().encode())
    print('sha256',hashlib.sha256(out.read_bytes()).hexdigest(),out)
