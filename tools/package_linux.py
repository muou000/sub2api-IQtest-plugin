"""Build the Linux release archive for the Sub2API IQ test scheduler."""

import argparse
import os
from pathlib import Path
import subprocess
import tarfile
import tempfile


ROOT = Path(__file__).resolve().parent.parent
RELEASE = "sub2api-iqtest-v0.2.0-linux"
ARCHITECTURES = ("amd64", "arm64")


def add_file(archive, source, path, mode=0o644):
    entry = archive.gettarinfo(str(source), f"{RELEASE}/{path}")
    entry.mode = mode
    entry.uid = entry.gid = 0
    entry.uname = entry.gname = "root"
    with source.open("rb") as contents:
        archive.addfile(entry, contents)


def build_package(go, output):
    go_root = subprocess.check_output([go, "env", "GOROOT"], cwd=ROOT, text=True)
    go_license = Path(go_root.strip()) / "LICENSE"
    docs = (
        "README.md",
        "deploy/iqtest.env.example",
        "deploy/nginx-iqtest.conf",
        "internal/modeltrace/PROVENANCE.md",
        "internal/modeltrace/modeltrace_LICENSE",
    )
    output.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix="iqtest-build-", dir=output.parent) as temporary:
        build_dir = Path(temporary)
        staged_archive = build_dir / RELEASE
        with tarfile.open(staged_archive, "w:gz") as archive:
            for arch in ARCHITECTURES:
                binary = build_dir / f"sub2api-iqtest-{arch}"
                env = {**os.environ, "GOOS": "linux", "GOARCH": arch, "CGO_ENABLED": "0"}
                subprocess.run(
                    [go, "build", "-buildvcs=false", "-trimpath", "-ldflags=-s -w", "-o", str(binary), "."],
                    cwd=ROOT,
                    env=env,
                    check=True,
                )
                add_file(archive, binary, f"linux-{arch}/sub2api-iqtest", mode=0o755)
            for path in docs:
                add_file(archive, ROOT / path, path)
            add_file(archive, go_license, "licenses/Go-BSD.txt")
        staged_archive.replace(output)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--go", default="go", help="Go executable")
    parser.add_argument("--output", type=Path, default=ROOT / "dist" / f"{RELEASE}.tar.gz")
    args = parser.parse_args()
    output = args.output.resolve()
    build_package(args.go, output)
    print(output)


if __name__ == "__main__":
    main()
