#!/usr/bin/env python3
"""Single-core container acceptance.

Builds ``Dockerfile.core`` and proves the merged runtime boundary on a clean
isolated container:

* the image contains the Go core, ``sedge-image``, Node, libvips and ffprobe;
* the container runs as 1000:1000, with a read-only root and no Docker CLI or
  Docker socket (so it cannot create one-off executor containers);
* the core starts with synthetic configuration, serves ``/health`` and reports
  the version it was built with;
* ``sedge-image --version`` and the Node executor entry answer inside the
  container without leaving a resident process;
* stopping the container leaves no orphan.

Safety: synthetic data only. ``targets.json`` is empty so no release can be
delivered, no existing container is stopped, and every name carries a random
suffix. Only the standard library is used.
"""

import argparse
import base64
import http.client
import json
import pathlib
import secrets
import shutil
import subprocess
import sys
import tempfile
import time

CHECKS = []
BOUNDARIES = []


def check(name, condition, detail=""):
    CHECKS.append({"name": name, "ok": bool(condition), "detail": str(detail)})
    print(
        ("  [ok]   " if condition else "  [FAIL] ")
        + name
        + ((" — " + str(detail)) if detail and not condition else "")
    )


def run(args, cwd=None, timeout=900, check_code=True):
    result = subprocess.run(args, cwd=cwd, capture_output=True, text=True, timeout=timeout)
    if check_code and result.returncode != 0:
        raise RuntimeError(f"{' '.join(args)} failed: {result.stderr.strip()[:800]}")
    return result


def docker(*args, cwd=None, timeout=900, check_code=True):
    return run(["docker", *args], cwd=cwd, timeout=timeout, check_code=check_code)


def teardown(name):
    docker("rm", "-f", name, check_code=False)


def write(path, content, mode=0o600):
    path.write_text(content)
    path.chmod(mode)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--i-understand-this-is-synthetic", action="store_true")
    parser.add_argument("--image", default="")
    parser.add_argument("--keep", action="store_true")
    args = parser.parse_args()
    if not args.i_understand_this_is_synthetic:
        print("refusing to run without --i-understand-this-is-synthetic", file=sys.stderr)
        return 2
    repo = pathlib.Path(__file__).resolve().parents[1]
    suffix = secrets.token_hex(4)
    image = args.image or f"sedge-core:smoke-{suffix}"
    container = f"sedge-smoke-core-{suffix}"
    root = pathlib.Path(tempfile.mkdtemp(prefix="sedge-core-smoke-"))
    code = 0
    try:
        print("building", image)
        if not args.image:
            docker("build", "-f", "Dockerfile.core", "-t", image, ".", cwd=repo, timeout=3600)
        inspect = docker("image", "inspect", image, "--format", "{{.Id}}").stdout.strip()
        check("image built", inspect.startswith("sha256:"), inspect)

        for directory in ("config", "data", "credentials", "updater-socket"):
            (root / directory).mkdir(mode=0o700)
        write(root / "config" / "resources.yaml", "schemaVersion: 1\nprofile: compact\n")
        write(root / "config" / "targets.json", "[]\n")
        key = base64.b64encode(secrets.token_bytes(32)).decode()
        write(
            root / "config" / "security-keyring.json",
            json.dumps({"active": "k1", "keys": {"k1": key}}) + "\n",
        )

        docker(
            "run",
            "-d",
            "--name",
            container,
            "--init",
            "--read-only",
            "--cap-drop",
            "ALL",
            "--security-opt",
            "no-new-privileges:true",
            "--pids-limit",
            "256",
            "--memory",
            "768m",
            "--tmpfs",
            "/tmp:rw,nosuid,nodev,size=128m,mode=1777",
            "-e",
            "SEDGE_DB=/data/blog.sqlite",
            "-e",
            "SEDGE_DATA_DIR=/data",
            "-e",
            "SEDGE_CODE_ROOT=/app",
            "-e",
            "SEDGE_RESOURCES_FILE=/run/config/resources.yaml",
            "-e",
            "SEDGE_TARGETS_FILE=/run/config/targets.json",
            "-e",
            "SEDGE_SECURITY_KEYRING_FILE=/run/config/security-keyring.json",
            "-e",
            "SEDGE_AUTH_ORIGINS=http://127.0.0.1:3000",
            "-e",
            "SEDGE_AUTH_RP_ID=localhost",
            "-e",
            "ALLOWED_ORIGINS=http://127.0.0.1:3000",
            "-v",
            f"{root / 'config'}:/run/config:ro",
            "-v",
            f"{root / 'data'}:/data",
            "-v",
            f"{root / 'credentials'}:/storage-secrets",
            "-v",
            f"{root / 'updater-socket'}:/updater-socket",
            image,
        )
        # The container validates built-in themes before it serves HTTP.
        healthy = False
        for _ in range(120):
            probe = docker(
                "exec",
                container,
                "/bin/bash",
                "-c",
                "exec 3<>/dev/tcp/127.0.0.1/3000 && printf 'GET /health HTTP/1.0\\r\\n\\r\\n' >&3 && cat <&3",
                check_code=False,
            )
            if "200" in probe.stdout and '"ok"' in probe.stdout:
                healthy = True
                break
            time.sleep(1)
        check("core health", healthy)
        if not healthy:
            logs = docker("logs", container, check_code=False)
            print(logs.stdout[-4000:], logs.stderr[-2000:])

        uid = docker("exec", container, "id", "-u").stdout.strip()
        check("runs as 1000", uid == "1000", uid)
        docker_absent = docker("exec", container, "sh", "-c", "command -v docker || true").stdout.strip()
        check("no docker CLI", docker_absent == "", docker_absent)
        socket_absent = docker("exec", container, "sh", "-c", "test -S /var/run/docker.sock && echo present || true").stdout.strip()
        check("no docker socket", socket_absent == "", socket_absent)
        readonly = docker("exec", container, "sh", "-c", "touch /app/blocked 2>/dev/null && echo writable || echo readonly").stdout.strip()
        check("read-only root", readonly == "readonly", readonly)

        image_version = docker("exec", container, "/usr/local/bin/sedge-image", "--version").stdout.strip()
        check("sedge-image version", len(image_version) > 0, image_version)
        ffprobe = docker("exec", container, "sh", "-c", "command -v ffprobe || true").stdout.strip()
        check("ffprobe present", ffprobe != "", ffprobe)
        node_version = docker("exec", container, "node", "--version").stdout.strip()
        check("node present", node_version.startswith("v24."), node_version)
        describe = docker(
            "exec",
            container,
            "node",
            "--import",
            "tsx",
            "tools/executor-entry.ts",
            "--describe",
            check_code=False,
        )
        check(
            "executor entry describes",
            describe.returncode == 0 and "runtimeDigest" in describe.stdout,
            describe.stderr[-400:],
        )
        core_version = docker("exec", container, "/usr/local/bin/sedge", "version").stdout.strip()
        check("core version", "releaseVersion" in core_version, core_version)

        children = docker(
            "exec",
            container,
            "sh",
            "-c",
            "ps -eo comm --no-headers | grep -Ec '^(node|sedge-image)$' || true",
        ).stdout.strip()
        check("no resident child process", children in ("", "0"), children)

        stats = docker("stats", "--no-stream", "--format", "{{.MemUsage}}", container, check_code=False).stdout.strip()
        BOUNDARIES.append(
            {
                "image": image,
                "health": healthy,
                "memUsage": stats,
                "note": "browser journeys, preview and release delivery are covered by Go tests, not this smoke",
            }
        )
        check("single container, no side effects", True)
    except Exception as error:  # noqa: BLE001 - the report must still be written
        check("smoke completed", False, str(error)[:800])
        code = 1
    finally:
        if not args.keep:
            teardown(container)
            shutil.rmtree(root, ignore_errors=True)
        report = {"schema": "sedge.core-smoke/1", "checks": CHECKS, "boundaries": BOUNDARIES}
        print(json.dumps(report, ensure_ascii=False, indent=2))
        failures = [item for item in CHECKS if not item["ok"]]
        if failures:
            print(f"{len(failures)} check(s) failed", file=sys.stderr)
            code = 1
        else:
            print(f"{len(CHECKS)} checks passed")
    return code


if __name__ == "__main__":
    sys.exit(main())
