"""Rerun the convergence probes without assuming that the starting tree fails.

The reference executables must have been rebuilt into --reference-build using
its recorded Go command. Existing deployments are never selected by this script.
"""
import argparse
import json
import os
from pathlib import Path
import secrets
import sys

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / 'convergence' / 'matrix'))
import deploy


def main():
    p = argparse.ArgumentParser()
    p.add_argument('phase', choices=['start', 'baseline', 'candidate', 'sub', 'sub-ws', 'stop-reference', 'stop'])
    p.add_argument('lab', type=Path)
    p.add_argument('--binary', type=Path)
    p.add_argument('--reference-build', type=Path)
    a = p.parse_args()
    os.umask(0o077)
    deploy.lab = a.lab.resolve()
    deploy.lab.mkdir(exist_ok=True)
    deploy.prefix = 'revalidation-' + secrets.token_hex(4) + '-' if a.phase == 'start' else deploy.read('prefix.json')
    if a.phase == 'start':
        deploy.start()
    elif a.phase in ('baseline', 'candidate'):
        if not a.binary:
            p.error('--binary is required')
        # Unlike the historical baseline-main phase, capture all three members.
        deploy.run_cpa(a.binary.resolve(), 'baseline-full' if a.phase == 'baseline' else 'cpa')
    elif a.phase in ('sub', 'sub-ws'):
        if not a.reference_build:
            p.error('--reference-build is required')
        deploy.LEGACY = a.reference_build.resolve()
        # The underlying deployer verifies the reference source manifest and
        # deterministic binary hashes before importing synthetic accounts.
        (deploy.run_sub if a.phase == 'sub' else deploy.run_sub_ws)()
    else:
        for role in reversed(list(deploy.read('containers.json'))):
            if a.phase != 'stop-reference' or role != 'sink':
                deploy.remove(role)


if __name__ == '__main__':
    main()
