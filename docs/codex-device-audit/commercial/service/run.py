"""Build local CPA variants and run a counterbalanced, network-isolated comparison."""
import argparse
import hashlib
import itertools
import json
import os
from pathlib import Path
import subprocess
import tempfile

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[3]
IMAGE = os.environ.get("CPA_AUDIT_IMAGE", "alpine:3.21")


def run(*args, **kw):
    return subprocess.run(args, check=True, **kw)


def sha(path):
    h = hashlib.sha256()
    with path.open("rb") as f:
        for block in iter(lambda: f.read(1048576), b""):
            h.update(block)
    return h.hexdigest()


def go(out, source, arch, probe=False, idle=False):
    tags = "codexdeviceaudit codexdevicecommercial"
    if idle:
        tags += " codexdeviceidle"
    flags = ["-c", "-tags", tags] if probe else []
    run("go", "test" if probe else "build", *flags, "-trimpath", "-buildvcs=false",
        "-mod=readonly", "-o", str(out),
        "./docs/codex-device-audit/service" if probe else "./cmd/server",
        cwd=source, env=dict(os.environ, CGO_ENABLED="0", GOOS="linux", GOARCH=arch))


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--output", type=Path, required=True, help="a new output directory")
    p.add_argument("--baseline", type=Path, required=True)
    p.add_argument("--candidate", type=Path)
    p.add_argument("--historic", type=Path)
    action = p.add_mutually_exclusive_group()
    action.add_argument("--profile", action="store_true", help="profile the baseline alone, separately from timing")
    action.add_argument("--reload-only", action="store_true", help="run just the live reload test on the supplied baseline")
    action.add_argument("--retention", action="store_true", help="measure retained heap after traffic stops")
    opt = p.parse_args()
    single = opt.profile or opt.reload_only or opt.retention
    if not single and not (opt.historic and opt.candidate):
        p.error("paired measurements require all three source trees")
    out = opt.output.resolve()
    out.mkdir(parents=True, exist_ok=False)
    info = json.loads(subprocess.check_output(["docker", "image", "inspect", IMAGE]))[0]
    arch = info["Architecture"]
    variants = {"baseline": opt.baseline}
    if not single:
        variants.update(historic=opt.historic, candidate=opt.candidate)
    # Six permutations give every version two placements in each position.
    # Within each replicate, all three versions see the same mode order.
    orders = list(itertools.permutations(("historic", "baseline", "candidate")))
    modes = list(itertools.permutations(("off", "device", "inject")))
    if single:
        orders, modes = [("baseline",)], [("device",)]
    go_version = subprocess.check_output(["go", "version"], text=True).strip()
    with tempfile.TemporaryDirectory() as build:
        tmp = Path(build)
        shared = tmp / "shared"
        shared.mkdir()
        (shared/"server").touch()
        go(shared/"probe", ROOT, arch, probe=True, idle=opt.retention)
        binaries = {}
        for name, src in variants.items():
            binaries[name] = tmp/name
            go(binaries[name], src, arch)
        run("openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
            "-subj", "/CN=chatgpt.com", "-addext", "subjectAltName=DNS:chatgpt.com",
            "-keyout", str(shared/"key.pem"), "-out", str(shared/"cert.pem"),
            stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        (out/"build.json").write_text(json.dumps({
            "go":go_version,"linux_arch":arch,"image":info["Id"],"cpus":2,"memory_mib":768,
            "hashes":{name:sha(path) for name,path in dict(binaries, probe=shared/"probe").items()},
            "orders":orders, "mode_orders":modes,
        }, indent=2)+"\n")
        for rep, (order, mode_order) in enumerate(zip(orders, modes), 1):
            for name in order:
                dest = out/f"{rep}-{name}"
                dest.mkdir()
                print(f"{dest.name}: {','.join(mode_order)}", flush=True)
                selector = "^TestCommercialDeviceService$"
                if opt.retention:
                    selector = "^TestCommercialHeapAfterIdle$"
                elif opt.reload_only:
                    selector = "^TestCommercialDeviceHotReloadTraffic$"
                elif not opt.profile and rep == 1:
                    selector = "^TestCommercialDevice(Service|HotReloadTraffic)$"
                with (dest/"test.log").open("w") as log:
                    proc = subprocess.run(["docker", "run", "--pull", "never", "--rm",
                        "--network", "none", "--add-host", "chatgpt.com:127.0.0.1", "--cpus=2",
                        "--memory=768m", "--tmpfs", "/tmp", "-w", "/tmp", "-v", f"{shared}:/audit:ro",
                        "-v", f"{binaries[name]}:/audit/server:ro", "-v", f"{dest}:/evidence",
                        "-e", "CPA_AUDIT_MODES="+",".join(mode_order), "-e", "GOMAXPROCS=2",
                        "-e", f"CPA_AUDIT_HEAP={int(rep==1 and not single)}",
                        "-e", f"CPA_AUDIT_PROFILE={int(opt.profile)}", "--entrypoint", "/audit/probe",
                        info["Id"], "-test.run="+selector, "-test.v", "-test.timeout=300s"],
                        stdout=log, stderr=subprocess.STDOUT)
                if proc.returncode:
                    raise SystemExit((dest/"test.log").read_text())
                if opt.profile:
                    for file in sorted(dest.glob("*.pprof")):
                        with file.with_suffix(".top.txt").open("w") as top:
                            run("go","tool","pprof","-top","-nodecount=40",str(binaries[name]),str(file),stdout=top)
                        with file.with_suffix(".device.txt").open("w") as filtered:
                            run("go","tool","pprof","-top","-cum","-nodecount=30","-focus=CodexDevice|codexDevice",
                                str(binaries[name]),str(file),stdout=filtered)

if __name__ == "__main__":
    main()
