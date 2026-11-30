"""Run the three-minute B/C device workload on the same isolated Linux image."""
import argparse
import json
import os
from pathlib import Path
import subprocess
import tempfile

from run import go, sha, ROOT, HERE, IMAGE


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--baseline", type=Path, required=True)
    p.add_argument("--candidate", type=Path, required=True)
    p.add_argument("--output", type=Path, required=True, help="new output directory")
    args = p.parse_args()
    out = args.output.resolve()
    out.mkdir(parents=True, exist_ok=False)
    info = json.loads(subprocess.check_output(["docker", "image", "inspect", IMAGE]))[0]
    arch = info["Architecture"]
    with tempfile.TemporaryDirectory() as build:
        tmp = Path(build)
        shared = tmp / "audit"
        shared.mkdir()
        (shared / "server").touch()
        virtual = ROOT / "docs/codex-device-audit/service/sustained_load_test.go"
        fixture = HERE / "sustained_test.go.in"
        overlay = tmp / "overlay.json"
        overlay.write_text(json.dumps({"Replace": {str(virtual): str(fixture)}}))
        subprocess.run(["go", "test", "-c", "-tags", "codexdeviceaudit codexdevicecommercial",
                        "-overlay", str(overlay), "-trimpath", "-buildvcs=false", "-mod=readonly",
                        "-o", str(shared / "probe"), "./docs/codex-device-audit/service"], check=True,
                       cwd=ROOT, env=dict(os.environ, CGO_ENABLED="0", GOOS="linux", GOARCH=arch))
        for version, src in [("baseline", args.baseline), ("candidate", args.candidate)]:
            go(tmp / version, src, arch)
        subprocess.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
                        "-subj", "/CN=chatgpt.com", "-addext", "subjectAltName=DNS:chatgpt.com",
                        "-keyout", str(shared / "key.pem"), "-out", str(shared / "cert.pem")],
                       check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        (out / "build.json").write_text(json.dumps({
            "go": subprocess.check_output(["go", "version"], text=True).strip(),
            "image": info["Id"], "arch": arch, "cpus": 2, "memory_mib": 768,
            "baseline": sha(tmp / "baseline"), "candidate": sha(tmp / "candidate"),
            "probe": sha(shared / "probe"), "fixture": sha(fixture), "driver": sha(Path(__file__)),
        }, indent=2) + "\n")
        failed = False
        for version in ("baseline", "candidate"):
            dest = out / version
            dest.mkdir()
            # The existing launcher opens this path for stdout/stderr.
            # Preserve probe failures and metrics without accumulating access logs.
            (dest / "server.log").symlink_to("/dev/null")
            print(f"Starting {version}", flush=True)
            try:
                with (dest / "test.log").open("w") as log:
                    result = subprocess.run([
                        "docker", "run", "--pull", "never", "--rm", "--network", "none",
                        "--add-host", "chatgpt.com:127.0.0.1", "--cpus=2", "--memory=768m",
                        "--tmpfs", "/tmp", "-w", "/tmp", "-e", "GOMAXPROCS=2",
                        "-v", f"{shared}:/audit:ro", "-v", f"{tmp / version}:/audit/server:ro",
                        "-v", f"{dest}:/evidence", "--entrypoint", "/audit/probe", info["Id"],
                        "-test.run=^TestCommercialSustainedLoad$", "-test.v", "-test.timeout=5m",
                    ], stdout=log, stderr=subprocess.STDOUT)
                (dest / "exit.txt").write_text(str(result.returncode) + "\n")
                failed |= result.returncode != 0
            finally:
                (dest / "server.log").unlink()
        if failed:
            raise SystemExit("A run failed; see each version's exit.txt and test.log")


if __name__ == "__main__":
    main()
