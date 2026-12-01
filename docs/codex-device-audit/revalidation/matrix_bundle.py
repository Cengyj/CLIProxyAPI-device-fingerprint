"""Bundle explicit public evidence; never archive deployment configs or keys."""
import argparse
import gzip
import hashlib
import io
import json
from pathlib import Path
import tarfile

HERE=Path(__file__).resolve().parent


def add(tar, name, data):
    info=tarfile.TarInfo(name)
    info.size=len(data)
    info.mode=0o644
    tar.addfile(info,io.BytesIO(data))


def main():
    p=argparse.ArgumentParser()
    p.add_argument('lab',type=Path)
    p.add_argument('output',type=Path)
    p.add_argument('--boundary',type=Path,action='append',default=[])
    p.add_argument('--build',type=Path,action='append',default=[])
    p.add_argument('--source-manifest',type=Path,action='append',default=[])
    p.add_argument('--result',type=Path,action='append',default=[])
    a=p.parse_args()
    labs=[a.lab,*a.boundary]
    secrets=[]
    for lab in labs:
        for key in [*lab.glob('*.key'),*lab.glob('key-*')]:
            if key.name!='key.pem':
                secrets.append(key.read_bytes().strip())
        secrets.extend(t.encode() for t in json.loads((lab/'members.json').read_text()))
        for env in lab.glob('*.env'):
            for line in env.read_bytes().splitlines():
                k,_,v=line.partition(b'=')
                if k in (b'ADMIN_PASSWORD',b'DATABASE_PASSWORD',b'JWT_SECRET'):
                    secrets.append(v)
    a.output.mkdir(exist_ok=True)
    result=a.output/'wire.tar.gz'
    with tarfile.open(result,'w:gz') as tar:
        for idx,lab in enumerate(labs):
            for path in sorted([*lab.glob('*.jsonl.gz'),*lab.glob('*-summary.json'),lab/'runtime.json',lab/'containers.json']):
                data=gzip.decompress(path.read_bytes()) if path.suffix=='.gz' else path.read_bytes()
                if any(s and s in data for s in secrets):
                    raise ValueError('secret found in '+path.name)
                add(tar,('main' if idx==0 else f'boundary-{idx}')+'/'+path.name.removesuffix('.gz'),data)
            if (lab/'ws.jsonl').exists():
                data=(lab/'ws.jsonl').read_bytes()
                if any(s and s in data for s in secrets):
                    raise ValueError('secret found in WS log')
                add(tar,'main/ws.jsonl',data)
        for idx,build in enumerate(a.build):
            for name in ['build.json','source.sha256','source-manifest.sha256']:
                path=build/name
                if path.exists():
                    add(tar,f'build-{idx}/'+name,path.read_bytes())
        for path in a.source_manifest:
            data=path.read_bytes()
            if any(secret and secret in data for secret in secrets):
                raise ValueError('secret found in source manifest '+path.name)
            add(tar,'source-manifests/'+path.name,data)
        for path in a.result:
            data=path.read_bytes()
            content=gzip.decompress(data) if path.suffix=='.gz' else data
            if any(secret and secret in content for secret in secrets):
                raise ValueError('secret found in result '+path.name)
            add(tar,'results/'+path.name,data)
        for directory in [HERE,HERE.parent/'convergence'/'matrix']:
            for path in sorted(directory.glob('*.py')):
                add(tar,'probes/'+directory.name+'/'+path.name,path.read_bytes())
    digest=hashlib.sha256(result.read_bytes()).hexdigest()
    (a.output/'wire.sha256').write_text(digest+'  wire.tar.gz\n')
    print(digest,result)


if __name__=='__main__': main()
