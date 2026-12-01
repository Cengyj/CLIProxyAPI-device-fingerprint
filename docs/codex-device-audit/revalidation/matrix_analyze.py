"""Validate current and frozen-start matrices, and retain value-level differences."""
import argparse
from collections import Counter
import gzip
import json
from pathlib import Path
import sys
import tempfile

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / 'convergence' / 'matrix'))
import analyze


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument('lab', type=Path)
    ap.add_argument('output', type=Path)
    ap.add_argument('--baseline-only', action='store_true')
    a = ap.parse_args()
    a.output.mkdir(exist_ok=True)
    baseline_out = a.output / 'baseline'
    baseline_out.mkdir(exist_ok=True)
    with tempfile.TemporaryDirectory() as temp:
        td = Path(temp)
        for member in analyze.MEMBERS:
            for mode in analyze.MODES:
                (td / f'cpa-{mode}-{member}-main.jsonl.gz').symlink_to(
                    (a.lab / f'baseline-full-{mode}-{member}-main.jsonl.gz').resolve())
        baseline_failures = analyze.check_main(td, ['cpa'], baseline_out)
    if a.baseline_only:
        print(json.dumps({'baseline_hard_failures': baseline_failures}))
        return
    candidate_out = a.output / 'candidate-and-reference'
    candidate_out.mkdir(exist_ok=True)
    candidate_failures = analyze.check_main(a.lab, ['cpa', 'sub'], candidate_out)
    summary = {}
    with gzip.open(a.output / 'baseline-candidate-deltas.jsonl.gz', 'wt') as detail:
        for member in analyze.MEMBERS:
            for mode in analyze.MODES:
                before = analyze.rows(a.lab, 'baseline-full', mode, member)
                after = analyze.rows(a.lab, 'cpa', mode, member)
                assert len(before) == len(after) == 100
                counts = Counter()
                for b, c in zip(before, after):
                    assert (b['input_raw'], b['input_headers']) == (c['input_raw'], c['input_headers'])
                    bf, cf = analyze.all_fields(b), analyze.all_fields(c)
                    delta = {}
                    for field in sorted(bf.keys() | cf.keys()):
                        if field not in bf:
                            action = 'add'
                        elif field not in cf:
                            action = 'remove'
                        elif bf[field] != cf[field]:
                            action = 'replace'
                        else:
                            action = 'equal'
                        counts[action] += 1
                        if action != 'equal':
                            delta[field] = {'action': action, 'before': bf.get(field), 'after': cf.get(field)}
                    counts['identical_requests'] += not delta
                    detail.write(json.dumps(dict(member=member, mode=mode, chat=c['chat'], turn=c['turn'], changes=delta)) + '\n')
                summary[f'{member}/{mode}'] = dict(counts)
    admin = {}
    for project in ('baseline-full', 'cpa'):
        cs = Counter()
        for mode in ('session', 'full'):
            for case in ('rules', 'rules-absent'):
                row = analyze.rows(a.lab, project, mode, 'M1', case)[0]
                f = analyze.fields(row)
                b = json.loads(row['raw'])
                assert b['audit_absent'] == 'admin-default'
                assert f['flat_session'] == 'admin-override' != f['session']
                assert f['flat_window'] is None and f['window'] == 'admin-header-window'
                assert (f['flat_thread'] == 'admin-default') == (case == 'rules-absent')
                cs['samples'] += 1
                cs['body_session_override'] += 1
                cs['header_window_override'] += 1
                cs['body_window_filter'] += 1
                cs['absent_thread_default' if case == 'rules-absent' else 'present_thread_preserved'] += 1
        admin[project] = dict(cs)
    chat = {}
    chat_rows = {}
    for phase in ('baseline', 'candidate'):
        rr = [json.loads(line) for line in gzip.open(a.lab / (phase + '-chat.jsonl.gz'), 'rt')]
        expected_cases = {'chat-' + transport + suffix for transport in ('json', 'stream') for suffix in ('', '-duplicate-cache', '-user-conversation')}
        assert len(rr) == 18 and {r['case'] for r in rr} == expected_cases
        assert len({r['input_headers']['X-Client-Request-Id'] for r in rr}) == 18
        if phase == 'candidate':
            assert len({dict(r['headers']).get('thread-id') for r in rr}) == 1
        for row in rr:
            if 'duplicate-cache' in row['case']:
                assert row['input_raw'].count('"prompt_cache_key"') == 2
        cases = {}
        chat_rows[phase] = rr
        for case in sorted({r['case'] for r in rr}):
            selected = [r for r in rr if r['case'] == case]
            assert len(selected) == 3
            request_ids = [dict(r['headers']).get('x-client-request-id') for r in selected]
            assert request_ids == [r['input_headers']['X-Client-Request-Id'] for r in selected]
            assert len(set(request_ids)) == 3
            threads = [dict(r['headers']).get('thread-id') for r in selected]
            caches = [json.loads(r['raw']).get('prompt_cache_key') for r in selected]
            if 'duplicate-cache' not in case:
                assert caches == ['cache-1', 'cache-2', 'cache-3']
            if phase == 'candidate':
                assert len(set(threads)) == 1
            elif case in ('chat-json', 'chat-stream'):
                assert len(set(threads)) == 3
            cases[case] = dict(rounds=3, unique_threads=len(set(threads)),
                               request_ids=request_ids, cache_keys=caches)
        chat[phase] = cases
    assert len(chat_rows['baseline']) == len(chat_rows['candidate'])
    for before, after in zip(chat_rows['baseline'], chat_rows['candidate']):
        assert (before['case'], before['turn'], before['input_raw'], before['input_headers']) == (after['case'], after['turn'], after['input_raw'], after['input_headers'])
        assert json.loads(before['raw']).get('prompt_cache_key') == json.loads(after['raw']).get('prompt_cache_key')
    report = dict(baseline_hard_failures=baseline_failures, candidate_hard_failures=candidate_failures,
                  baseline_candidate=summary, administrator_intended_differences=admin, chat=chat)
    (a.output / 'summary.json').write_text(json.dumps(report, indent=2) + '\n')
    print(json.dumps(report, indent=2))
    if candidate_failures:
        raise SystemExit(1)


if __name__ == '__main__':
    main()
