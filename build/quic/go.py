"""Run go build or go test with the QUIC endpoint on the project's pinned Pion."""
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile


def main():
    if len(sys.argv) < 2 or sys.argv[1] not in ("build", "test"):
        sys.exit("usage: python3 build/quic/go.py {build|test} [go flags and packages]")
    here = Path(__file__).resolve().parent
    root = here.parents[1]
    module = "github.com/pion/webrtc/v4"
    environment = dict(os.environ, GOWORK="off")
    with tempfile.TemporaryDirectory(prefix="uulink-quic-build-") as directory:
        temp = Path(directory)
        dep = json.loads(subprocess.check_output(
            ["go", "mod", "download", "-json", module], cwd=root, env=environment,
        ))
        pion = temp / "webrtc"
        shutil.copytree(dep["Dir"], pion)
        pion.chmod(0o700)
        shutil.copyfile(here / "pion_endpoint.go.in", pion / "uulink_quic_endpoint.go")
        modfile = temp / "go.mod"
        shutil.copyfile(root / "go.mod", modfile)
        shutil.copyfile(root / "go.sum", temp / "go.sum")
        subprocess.run(["go", "mod", "edit", f"-modfile={modfile}", f"-replace={module}={pion}"],
                       cwd=root, env=environment, check=True)
        tags = "uulink_quic,integration" if sys.argv[1] == "test" else "uulink_quic"
        return subprocess.run(["go", sys.argv[1], f"-modfile={modfile}", f"-tags={tags}",
                               *sys.argv[2:]], cwd=root, env=environment).returncode


if __name__ == "__main__":
    sys.exit(main())
