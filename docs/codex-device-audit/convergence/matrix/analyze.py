"""Compare complete paired records and assert CPA wire semantics. Python standard library."""
from collections import Counter, defaultdict
import argparse
import gzip
import json
from pathlib import Path

INSTALL = 'x-codex-installation-id'
WINDOW = 'x-codex-window-id'
TURN = 'x-codex-turn-metadata'
MODES = ('off','device','session','full')
MEMBERS = ('M1','M2','M3')
MEASURES = ('head_install','flat_install','ht_install','bt_install','session','thread','window',
            'request','cache','flat_session','flat_thread','flat_window','ht_session','bt_session',
            'ht_thread','bt_thread','ht_turn','bt_turn','ht_start','bt_start')


def object_value(v):
    if isinstance(v,str):
        try:
            v = json.loads(v)
        except ValueError:
            return {}
    return v if isinstance(v,dict) else {}


def fields(row):
    headers = dict(row['headers'])
    body = json.loads(row['raw'])
    cm = object_value(body.get('client_metadata'))
    ht = object_value(headers.get(TURN))
    bt = object_value(cm.get(TURN))
    data = {'head_install': headers.get(INSTALL), 'flat_install': cm.get(INSTALL),
            'ht_install': ht.get('installation_id'),'bt_install':bt.get('installation_id'),
            'session':headers.get('session_id', headers.get('session-id')), 'thread':headers.get('thread-id'),
            'window':headers.get(WINDOW), 'request':headers.get('x-client-request-id'),
            'cache':body.get('prompt_cache_key'), 'flat_session':cm.get('session_id'),
            'flat_thread':cm.get('thread_id'),'flat_window':cm.get(WINDOW)}
    for name, obj in [('ht',ht),('bt',bt)]:
        for k,suffix in [('session_id','session'),('thread_id','thread'),('turn_id','turn'),
                         ('turn_started_at_unix_ms','start')]:
            data[name+'_'+suffix] = obj.get(k)
    return data


def flatten(obj, result, path):
    if isinstance(obj,dict):
        result[path] = {'type':'object'}
        for k,v in obj.items():
            flatten(v, result, path+'/'+k.replace('~','~0').replace('/','~1'))
    elif isinstance(obj,list):
        result[path] = {'type':'array','length':len(obj)}
        for i,v in enumerate(obj):
            flatten(v,result,path+'/'+str(i))
    else:
        result[path] = obj


def all_fields(row):
    result = {}
    hdr = defaultdict(list)
    for k,v in row['headers']:
        hdr[k].append(v)
    for k, values in hdr.items():
        result['header/'+k] = values
        if k == TURN:
            for i,v in enumerate(values):
                flatten(object_value(v), result, f'header-turn/{i}')
    b = json.loads(row['raw'])
    flatten(b, result, 'body')
    cm = object_value(b.get('client_metadata'))
    if TURN in cm:
        flatten(object_value(cm[TURN]), result, 'body-turn')
    return result


def rows(folder, project, mode, member, case='main'):
    p = folder/f'{project}-{mode}-{member}-{case}.jsonl.gz'
    return [json.loads(l) for l in gzip.open(p,'rt')]


def check_main(folder, projects, out):
    summary = {}
    comparison = {}
    errors = []
    paired_raw = {}
    transitions = ('add','replace','remove','equal')
    def require(ok, message):
        if not ok and message not in errors:
            errors.append(message)

    with gzip.open(out/'paired.jsonl.gz','wt') as detail:
        for project in projects:
            sessions = defaultdict(dict)
            installs = defaultdict(dict)
            for member in MEMBERS:
                off = rows(folder, project, 'off', member)
                ofields = [fields(r) for r in off]
                originals = [all_fields(r) for r in off]
                for mode in MODES:
                    group = '/'.join((project, member, mode))
                    rr = rows(folder, project, mode, member)
                    values = [fields(r) for r in rr]
                    expected_rounds = [(c,t) for c in range(1,21) for t in range(1,6)]
                    require([(r['chat'],r['turn']) for r in rr] == expected_rounds, group+' missing or duplicate rows')
                    stats = {k:[len(v),len(set(v))] for k in MEASURES
                             for v in [[row[k] for row in values if row[k] is not None]]}
                    count = defaultdict(Counter)
                    for r, f, base, bfields, source in zip(rr, values, off, originals, ofields):
                        chat, turn = r['chat'], r['turn']
                        sample = (chat, turn)
                        rr0 = paired_raw.setdefault(sample, (r['input_raw'], r['input_headers']))
                        require(rr0 == (r['input_raw'], r['input_headers']), group+' changed client input')
                        upstream = json.loads(r['raw'])
                        require(r['completed_count'] == 1 and r['http_status']==200 and r['final']['id']==r['response_id']
                                and r['final']['output'][0]['content'][0]['text']==r['receipt']
                                and r['history_ok'] and r['workspace_ok'] and r['member']==member,
                                group+' wrong receipt/credential')
                        new_fields = all_fields(r)
                        changes = {}
                        for path in sorted(bfields.keys() | new_fields.keys()):
                            if path not in new_fields:
                                change = 'remove'
                            elif path not in bfields:
                                change = 'add'
                            elif bfields[path] != new_fields[path]:
                                change = 'replace'
                            else:
                                change = 'equal'
                            count[path][change] += 1
                            if change != 'equal':
                                changes[path] = dict(action=change, off=bfields.get(path), mode=new_fields.get(path))
                        detail.write(json.dumps(dict(project=project, member=member, mode=mode, chat=chat,
                                                     turn=turn, changes=changes),separators=(',',':'))+'\n')
                        if project != 'cpa':
                            continue
                        require(upstream['input'] == json.loads(base['raw'])['input'],group+' altered history or tool IDs')
                        if mode in ('device','session','full'):
                            for location in ('flat_install','ht_install','bt_install'):
                                if f[location] is not None:
                                    require(f['head_install']==f[location],group+' installation mismatch '+location)
                            require(f['cache']==source['cache'] and f['cache']==json.loads(r['input_raw'])['prompt_cache_key'],
                                    group+' cache key mismatch')
                            require(f['request']==source['request']==r['input_headers']['x-client-request-id'],
                                    group+' wrong explicit request ID')
                        if mode=='device':
                            for k in ('session','thread','window','ht_session','bt_session','ht_thread','bt_thread','ht_turn','bt_turn','ht_start','bt_start'):
                                require(f[k]==source[k], group+' device changed '+k)
                        if mode in ('session','full'):
                            for k in ('session','thread','window'):
                                require(bool(f[k]),group+' missing '+k)
                                if f['flat_'+k] is not None:
                                    require(f['flat_'+k]==f[k],group+' flat mismatch '+k)
                            for name,v in r['headers']:
                                if name in ('session_id','session-id'):
                                    require(v==f['session'],group+' header alias mismatch')
                            require(f['window']==f['thread']+':0',group+' window mismatch')
                            if mode=='full':
                                require(f['session']==f['thread'],group+' full thread mismatch')
                            if f['ht_turn']:
                                require(f['ht_turn']==f['bt_turn'] and f['ht_start']==f['bt_start'],group+' mismatched turn identity')
                                incoming = object_value(r['input_headers'].get(TURN))
                                require(f['ht_turn']==incoming['turn_id'] and f['ht_start']==incoming['turn_started_at_unix_ms'],
                                        group+' explicit turn identity changed')
                            for k in ('session','thread'):
                                if f['ht_'+k] is not None:
                                    require(f['ht_'+k]==f['bt_'+k]==f[k],group+' nested mismatch '+k)
                    if mode in ('device','session','full'):
                        installs[mode][member] = values[0]['head_install']
                    if mode in ('session','full'):
                        sessions[mode][member] = values[0]['session']
                    for k in ('session','thread','turn','start'):
                        overlap = [r for r in values if r['ht_'+k] is not None and r['bt_'+k] is not None]
                        stats['head_body_equal_'+k] = [sum(r['ht_'+k]==r['bt_'+k] for r in overlap), len(overlap)]
                    if project == 'cpa':
                        if mode != 'off':
                            for k, expectation in (('head_install',[100,1]),('flat_install',[100,1]),
                                                   ('ht_install',[50,1]),('bt_install',[50,1]),('request',[100,100])):
                                require(stats[k]==expectation,group+' cardinality '+k)
                        if mode in ('session','full'):
                            require(stats['session']==[100,1],group+' session cardinality')
                            expected = [100,20 if mode=='session' else 1]
                            require(stats['thread']==expected and stats['window']==expected,group+' thread/window cardinality')
                            require(all(len({v['thread'] for v in values[i:i+5]})==1 for i in range(0,100,5)),
                                    group+' five rounds unstable')
                            for k in ('session','thread','turn','start'):
                                require(stats['head_body_equal_'+k]==[50,50],group+' overlap '+k)
                    summary[group] = stats
                    comparison[group] = {p:[c[k] for k in transitions] for p,c in count.items()}
            if project=='cpa':
                require(sessions['full']==sessions['session'] and len(set(sessions['full'].values()))==3,
                        'subjects shared S or changed S across modes')
                require(installs['device']==installs['session']==installs['full'] and len(set(installs['device'].values()))==3,
                        'installation changed across modes or subjects')
    (out/'counts.json').write_text(json.dumps({'main_rows':1200*len(projects),'hard_failures':errors,'groups':summary},indent=2)+'\n')
    with gzip.open(out/'field-counts.json.gz','wt') as f:
        json.dump({'order':transitions,'groups':comparison},f)
    return errors


if __name__=='__main__':
    ap=argparse.ArgumentParser()
    ap.add_argument('folder',type=Path)
    ap.add_argument('output',type=Path)
    ap.add_argument('--projects',nargs='+',default=['cpa','sub'])
    args=ap.parse_args()
    args.output.mkdir(exist_ok=True)
    failures=check_main(args.folder,args.projects,args.output)
    if failures:
        raise SystemExit('\n'.join(failures))
