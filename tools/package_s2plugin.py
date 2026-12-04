"""Build an Ed25519-signed Sub2API v0.2.27 plugin package."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import subprocess
import tempfile
import zipfile


ROOT = Path(__file__).resolve().parent.parent
VERSION = "0.3.0"
SOURCE_MODULE = "github.com/Wei-Shaw/sub2api"


def command(go, *args, env=None):
    return subprocess.check_output([go, *args], cwd=ROOT, text=True, env=env).strip()


def license_files(go, env):
    licenses = {}
    templates = '{{with .Module}}{{.Path}}|{{.Dir}}{{end}}'
    deps = command(go, "list", "-deps", "-tags=s2plugin", "-f", templates, ".", env=env)
    for line in set(deps.splitlines()):
        if "|" not in line:
            continue
        name, directory = line.split("|", 1)
        if not directory or Path(directory).resolve() == ROOT:
            continue
        source = Path(directory)
        safe_name = name.replace("/", "_")
        for file in sorted(source.iterdir()):
            if file.is_file() and file.name.upper().startswith(("LICENSE", "COPYING", "NOTICE")):
                licenses[f"licenses/{safe_name}/{file.name}"] = file
        if name == SOURCE_MODULE:
            source = source / "pkg/pluginapi/v1"
            for file in sorted(source.iterdir()):
                if file.is_file() and file.suffix in (".go", ".proto"):
                    licenses[f"source/sub2api-pluginapi-v1/{file.name}"] = file
    return licenses


def add_member(archive, name, data, executable=False):
    entry = zipfile.ZipInfo(name)
    entry.create_system = 3
    entry.external_attr = (0o100755 if executable else 0o100644) << 16
    archive.writestr(entry, data, compress_type=zipfile.ZIP_DEFLATED, compresslevel=6)


def build(go, output, private_key):
    output.parent.mkdir(parents=True, exist_ok=True)
    runtime_map = {}
    first_env = None
    with tempfile.TemporaryDirectory(prefix="iqtest-native-", dir=output.parent) as staging:
        work = Path(staging)
        payloads = {}
        for arch in ("amd64", "arm64"):
            env = {**os.environ, "GOOS": "linux", "GOARCH": arch, "CGO_ENABLED": "0"}
            if first_env is None:
                first_env = env
            binary = work / f"sub2api-iqtest-{arch}"
            subprocess.run([go, "build", "-tags=s2plugin", "-buildvcs=false", "-trimpath", "-ldflags=-s -w", "-o", str(binary), "."], cwd=ROOT, env=env, check=True)
            name = f"runtimes/linux-{arch}/sub2api-iqtest"
            runtime_map[f"linux-{arch}"] = {"path": name}
            payloads[name] = binary
        ui_dir = ROOT / "plugin-ui"
        for file in sorted(ui_dir.rglob("*")):
            if file.is_file():
                payloads["ui/" + file.relative_to(ui_dir).as_posix()] = file
        if "ui/index.html" not in payloads:
            raise ValueError("Missing native plugin configuration UI")
        payloads.update(license_files(go, first_env))
        goroot = Path(command(go,"env", "GOROOT"))
        payloads["licenses/Go-BSD.txt"] = goroot / "LICENSE"
        payloads["licenses/ModelTrace-MIT.txt"] = ROOT / "internal/modeltrace/modeltrace_LICENSE"
        payloads["licenses/ModelTrace-PROVENANCE.md"] = ROOT / "internal/modeltrace/PROVENANCE.md"
        payloads["licenses/GPL-3.0.txt"] = ROOT / "deploy/GPL-3.0.txt"
        manifest = {
            "schema_version": 1,
            "id": "local.muou000.sub2api-iqtest",
            "name": "Sub2API 模型降智检测",
            "version": VERSION,
            "description": "定时 ModelTrace 检测与用户报告，兼容 Sub2API OAuth 传输协议。",
            "author": "muou000",
            "requires": {"sub2api": ">=0.2.27 <0.2.28", "recommended_sub2api_version": "0.2.27", "plugin_protocol": 1, "transport_api": 1, "ui_bridge": 1},
            "capabilities": [{"id": "openai.oauth.outbound_transport.v1", "platform": "openai", "account_type": "oauth"}],
            "runtimes": runtime_map,
            "ui": {"entrypoint": "ui/index.html"},
            "files": {name: hashlib.sha256(path.read_bytes()).hexdigest() for name, path in sorted(payloads.items())},
        }
        manifest_file = work / "manifest.json"
        manifest_file.write_bytes((json.dumps(manifest, ensure_ascii=False, indent=2) + "\n").encode("utf-8"))
        signature = json.loads(command(go, "run", "./tools/signplugin", "-key", str(private_key), "-manifest", str(manifest_file)))
        key_id = signature["key_id"]
        public_key = signature.pop("public_key")
        temporary = work / output.name
        executable_paths = {r["path"] for r in runtime_map.values()}
        with zipfile.ZipFile(temporary, "w") as archive:
            add_member(archive, "manifest.json", manifest_file.read_bytes())
            add_member(archive, "signature.json", (json.dumps(signature, indent=2) + "\n").encode())
            for name, path in sorted(payloads.items()):
                add_member(archive, name, path.read_bytes(), name in executable_paths)
        temporary.replace(output)
    trust = output.with_suffix(".trusted-publisher.yaml")
    trust.write_text(f'plugins:\n  trusted_publishers:\n    {key_id}: "{public_key}"\n', encoding="utf-8")
    checksum = output.with_suffix(".sha256.txt")
    checksum.write_text(f"{hashlib.sha256(output.read_bytes()).hexdigest()}  {output.name}\n", encoding="utf-8")
    print(f"{output}\n{trust}\n{checksum}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--go", default="go")
    parser.add_argument("--output", type=Path, default=ROOT / "dist" / f"sub2api-iqtest-{VERSION}.s2plugin")
    parser.add_argument("--key", type=Path, default=Path.home() / ".sub2api-iqtest" / "publisher.seed")
    args = parser.parse_args()
    build(args.go, args.output.resolve(), args.key.resolve())


if __name__ == "__main__":
    main()
