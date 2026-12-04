"""Build the self-contained static page and its Sub2API menu template."""

import argparse
import base64
import gzip
import hashlib
import os
from pathlib import Path
import subprocess
import tempfile
import zipfile


ROOT = Path(__file__).resolve().parent.parent


def sha256_source(source):
    digest = base64.b64encode(hashlib.sha256(source.encode("utf-8")).digest()).decode("ascii")
    return f"'sha256-{digest}'"


def build_page(go):
    goroot = Path(subprocess.check_output([go, "env", "GOROOT"], cwd=ROOT, text=True).strip())
    runtime = goroot / "lib/wasm/wasm_exec.js"
    if not runtime.is_file():
        runtime = goroot / "misc/wasm/wasm_exec.js"
    with tempfile.TemporaryDirectory() as work:
        wasm = Path(work) / "iqtest.wasm"
        env = {**os.environ, "GOOS": "js", "GOARCH": "wasm", "CGO_ENABLED": "0"}
        subprocess.run([go, "build", "-buildvcs=false", "-trimpath", "-ldflags=-s -w", "-o", wasm, "."], cwd=ROOT, env=env, check=True)
        encoded = base64.b64encode(gzip.compress(wasm.read_bytes(), mtime=0)).decode("ascii")

    page = (ROOT / "web/index.html").read_text(encoding="utf-8")
    css = (ROOT / "web/style.css").read_text(encoding="utf-8")
    scripts = [runtime, ROOT / "web/static.js", ROOT / "web/app.js"]
    scripts = [path.read_text(encoding="utf-8") for path in scripts]
    style_hash = sha256_source(css)
    script_hashes = " ".join(sha256_source(source) for source in scripts)
    policy = (f"default-src 'none'; base-uri 'none'; form-action 'none'; connect-src 'self'; "
              f"style-src {style_hash}; script-src 'wasm-unsafe-eval' {script_hashes}")
    style_link = '  <link rel="stylesheet" href="./style.css">'
    script_link = '  <script defer src="./app.js"></script>\n'
    if style_link not in page or script_link not in page or "</body>" not in page:
        raise ValueError("The static page template no longer has the expected asset markers")
    page = page.replace(style_link, f'  <meta http-equiv="Content-Security-Policy" content="{policy}">\n  <style>{css}</style>')
    page = page.replace(script_link, "")
    template = f'<template id="iqtest-wasm">{encoded}</template>\n'
    tags = "\n".join(f"<script>{source}</script>" for source in scripts)
    return page.replace("</body>", f"{template}{tags}\n</body>"), goroot / "LICENSE"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--go", default="go", help="Go executable")
    parser.add_argument("--output", type=Path, default=ROOT / "dist/sub2api-iqtest-static.zip")
    args = parser.parse_args()
    page, go_license = build_page(args.go)
    args.output.parent.mkdir(parents=True, exist_ok=True)
    with zipfile.ZipFile(args.output, "w", zipfile.ZIP_DEFLATED, compresslevel=9) as archive:
        archive.writestr("iqtest.html", page.encode("utf-8"))
        archive.write(ROOT / "deploy/static/iqtest.md", "iqtest.md")
        archive.write(ROOT / "deploy/static/README.md", "README.md")
        archive.write(ROOT / "internal/modeltrace/modeltrace_LICENSE", "licenses/ModelTrace-MIT.txt")
        archive.write(go_license, "licenses/Go-BSD.txt")
    digest = hashlib.sha256(args.output.read_bytes()).hexdigest()
    print(f"{args.output} ({args.output.stat().st_size:,} bytes)\nSHA-256 {digest}")


if __name__ == "__main__":
    main()
