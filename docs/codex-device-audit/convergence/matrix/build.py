"""Build a Linux candidate from one consistent copy, recording exact build inputs."""
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys

repo, target = map(lambda p: Path(p).resolve(), sys.argv[1:])
target.mkdir(exist_ok=False)
snapshot=target/'source'
snapshot.mkdir()
listing=subprocess.check_output(['git','ls-files','-z','-co','--exclude-standard'],cwd=repo)
paths=sorted(set(os.fsdecode(p) for p in listing.split(b'\0') if p
                 and not p.startswith(b'docs/codex-device-audit/convergence/')))
def manifest(source):
    return ''.join(hashlib.sha256((source/p).read_bytes()).hexdigest()+'  '+p+'\n' for p in paths)
before=manifest(repo)
for p in paths:
    dest=snapshot/p
    dest.parent.mkdir(parents=True,exist_ok=True)
    shutil.copyfile(repo/p, dest)
assert before==manifest(snapshot)==manifest(repo), 'source changed during copy; choose a fresh output directory'
(target/'source.sha256').write_text(before)
flags=['go','build','-mod=readonly','-buildvcs=false','-trimpath','-ldflags=-s -w',
       '-o',str(target/'server'), './cmd/server']
env={'CGO_ENABLED':'0','GOOS':'linux','GOARCH':'arm64','GOPROXY':'off'}
subprocess.run(flags,cwd=snapshot,env=os.environ|env,check=True)
meta={'head':subprocess.check_output(['git','rev-parse','HEAD'],cwd=repo,text=True).strip(),
      'source_manifest':hashlib.sha256(before.encode()).hexdigest(), 'source_files':len(paths),
      'server':hashlib.sha256((target/'server').read_bytes()).hexdigest(),
      'go':subprocess.check_output(['go','version'],text=True).strip(), 'argv':flags, 'env':env,
      'probe':{p.name:hashlib.sha256(p.read_bytes()).hexdigest() for p in Path(__file__).parent.glob('*.py')}}
(target/'build.json').write_text(json.dumps(meta,indent=2)+'\n')
print(meta['server'])
