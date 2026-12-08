"""Local owner entrypoint for the isolated Core patch runner."""

import argparse
import datetime as dt
import hashlib
import json
import os
from pathlib import Path
import re
import selectors
import shutil
import signal
import stat
import subprocess
import sys
import tarfile
import tempfile
import time
import uuid


REPO = Path(__file__).resolve().parents[2]
RECIPE = Path(__file__).resolve().parent
GO_IMAGE = "docker.io/library/golang:1.26-bookworm@sha256:ea47ee45f1284d60f9cc09cb2c3bb4f508c256b640bd8bb30342ff13d1adcb52"
IMAGE = re.compile(r"(?:[a-zA-Z0-9][a-zA-Z0-9./:_-]*@)?sha256:[a-f0-9]{64}")
SHA = re.compile(r"[a-f0-9]{64}")
COMMIT = re.compile(r"[a-f0-9]{40}")
MAX_PATCH = 512 * 1024
MAX_LOG = 64 * 1024
JOB_SECONDS = 900
LOCKS = ("go/go.mod", "go/go.sum", "go/protocol/go.mod", "go/protocol/go.sum")
DRIVERS_PIN = "drivers/BUNDLED_SOURCE.json"
CONTAINER_JOB_LABEL = "org.sourceful.ftw.repair-lab.job"
PROXY_NAMES = ("HTTP_PROXY", "HTTPS_PROXY", "FTP_PROXY", "ALL_PROXY", "NO_PROXY")
SUITES = {
    "core": ["go:./...", "go/protocol:./..."],
    "api": ["./internal/api", "./internal/appproto", "./internal/apiauth"],
    "drivers": ["./internal/drivers", "./internal/mqtt", "./internal/modbus"],
    "control": ["./internal/control", "./internal/loadpoint"],
}


class LabStopped(Exception):
    pass


def utc_now():
    return dt.datetime.now(dt.timezone.utc).isoformat(timespec="seconds")


def utc_interrupt(_signum, _frame):
    raise LabStopped("interrupted")


def safe_log(data):
    text = data.decode("utf-8", errors="replace")
    # A compiler error or a candidate test may print terminal escapes.
    return "".join(c for c in text if c in "\n\t" or c.isprintable())


def quiet_command(argv, reason, timeout=25, env=None):
    try:
        result = subprocess.run(argv, stdin=subprocess.DEVNULL, capture_output=True,
                                check=False, timeout=timeout, env=env)
    except (OSError, subprocess.TimeoutExpired) as exc:
        raise LabStopped(reason) from exc
    if result.returncode:
        print(safe_log(result.stderr[-MAX_LOG:]), file=sys.stderr, end="")
        raise LabStopped(reason)
    return result.stdout


class Docker:
    def __init__(self):
        if shutil.which("docker") is None:
            raise LabStopped("docker_unavailable")
        # Do not silently use a remote Docker context with local-looking paths.
        address = os.environ.get("DOCKER_HOST")
        if os.environ.get("DOCKER_CONTEXT") or not address:
            active = quiet_command(["docker", "context", "show"], "docker_unavailable").decode().strip()
            address = quiet_command(["docker", "context", "inspect", active,
                                     "--format", '{{.Endpoints.docker.Host}}'],
                                    "docker_unavailable").decode().strip()
        if not address.startswith("unix:///"):
            raise LabStopped("local_docker_required")
        self.command = ["docker", "--host", address]
        self.env = os.environ.copy()
        for key in ("DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_TLS", "DOCKER_TLS_VERIFY", "DOCKER_CERT_PATH"):
            self.env.pop(key, None)
        engine = self.json("info", "--format", "{{json .}}", reason="docker_unavailable")
        if engine.get("OSType") != "linux" or engine.get("CgroupVersion") != "2" or not all(
            engine.get(key) for key in ("MemoryLimit", "SwapLimit", "PidsLimit")
        ):
            raise LabStopped("docker_limits_unavailable")

    def call(self, *args, reason):
        return quiet_command([*self.command, *args], reason, env=self.env).decode().strip()

    def json(self, *args, reason):
        try:
            return json.loads(self.call(*args, reason=reason))
        except (ValueError, UnicodeError) as exc:
            raise LabStopped(reason) from exc

    def inspect(self, reference, commit):
        image = self.json("image", "inspect", reference, "--format", "{{json .}}",
                          reason="prepared_image_unavailable")
        config = image.get("Config") or {}
        labels = config.get("Labels") or {}
        if (labels.get("org.sourceful.ftw.repair-lab") != "1" or
                labels.get("org.opencontainers.image.revision") != commit or config.get("Volumes")):
            raise LabStopped("prepared_image_does_not_match_base")
        image_id = image.get("Id", "")
        if not re.fullmatch(r"sha256:[a-f0-9]{64}", image_id):
            raise LabStopped("prepared_image_unavailable")
        return image_id

    def cleanup(self, name):
        # A failed create must never let this process remove somebody else's
        # container, even if a daemon returns a name collision.
        try:
            record = subprocess.run(
                [*self.command, "container", "inspect", name, "--format", "{{json .}}"],
                stdin=subprocess.DEVNULL, capture_output=True, timeout=20, env=self.env,
            )
            if record.returncode:
                return any(error in record.stderr for error in (b"No such container", b"No such object"))
            info = json.loads(record.stdout)
            if (info.get("Config", {}).get("Labels") or {}).get(CONTAINER_JOB_LABEL) != name:
                return False
            result = subprocess.run([*self.command, "rm", "-f", "-v", info["Id"]],
                                    stdin=subprocess.DEVNULL, capture_output=True, timeout=20, env=self.env)
        except (OSError, KeyError, ValueError, subprocess.TimeoutExpired):
            return False
        return result.returncode == 0 or b"No such container" in result.stderr


def verify_base(commit):
    if not COMMIT.fullmatch(commit):
        raise LabStopped("invalid_base_commit")
    resolved = quiet_command(["git", "--no-replace-objects", "-C", str(REPO), "rev-parse",
                              "--verify", f"{commit}^{{commit}}"], "base_commit_unavailable")
    if resolved.decode().strip() != commit:
        raise LabStopped("base_commit_unavailable")


def archive_base(commit, destination, *paths):
    quiet_command(["git", "--no-replace-objects", "-C", str(REPO), "archive", "--format=tar",
                   "--output", str(destination), commit, *paths], "base_archive_unavailable", timeout=60)


def read_archive_file(archive, name, maximum):
    member = archive.getmember(name)
    if not member.isfile() or not 0 < member.size <= maximum:
        raise ValueError(f"invalid archive file: {name}")
    with archive.extractfile(member) as source:
        return source.read()


def prepare_inputs(commit, path, output):
    base_tar = path / "inputs.tar"
    archive_base(commit, base_tar, *LOCKS, DRIVERS_PIN)
    try:
        with tarfile.open(base_tar) as archive:
            for name in (*LOCKS, DRIVERS_PIN):
                file = output / name
                file.parent.mkdir(parents=True, exist_ok=True)
                file.write_bytes(read_archive_file(archive, name, 1024 * 1024))
        pin = json.loads((output / DRIVERS_PIN).read_text(encoding="utf-8"))
        revision = pin["commit"]
        names = pin["drivers"]
        if (pin["repository"] != "srcfl/device-drivers" or pin["source_dir"] != "drivers/lua" or
                not isinstance(revision, str) or not COMMIT.fullmatch(revision) or
                not isinstance(names, list) or not 0 < len(names) <= 256 or
                not all(isinstance(name, str) and re.fullmatch(r"[a-z0-9_-]+", name) for name in names)):
            raise ValueError("invalid bundled driver pin")
        driver_tar = path / "drivers.tar.gz"
        quiet_command(["curl", "-q", "--fail", "--silent", "--show-error", "--location", "--proto", "=https",
                       "--proto-redir", "=https", "--max-filesize", str(50 * 1024 * 1024),
                       "--output", str(driver_tar),
                       f"https://codeload.github.com/srcfl/device-drivers/tar.gz/{revision}"],
                      "bundled_drivers_unavailable", 120)
        with tarfile.open(driver_tar) as archive:
            for name in names:
                lua = read_archive_file(archive, f"device-drivers-{revision}/drivers/lua/{name}.lua", 1024 * 1024)
                (output / "drivers" / f"{name}.lua").write_bytes(lua)
    except (OSError, KeyError, TypeError, ValueError, tarfile.TarError) as exc:
        raise LabStopped("prepared_inputs_unavailable") from exc


def prepare(args):
    verify_base(args.base)
    if not IMAGE.fullmatch(args.toolchain) or "@" not in args.toolchain:
        raise LabStopped("pinned_toolchain_required")
    docker = Docker()
    with tempfile.TemporaryDirectory(prefix="ftw-repair-prepare-", dir="/tmp") as work:
        path = Path(work)
        source = path / "image"
        source.mkdir()
        # Prepare exact trusted inputs before any proposed patch is even read.
        prepare_inputs(args.base, path, source)
        shutil.copyfile(RECIPE / "Dockerfile", source / "Dockerfile")
        shutil.copyfile(RECIPE / "worker.sh", source / "worker.sh")
        iidfile = path / "image-id"
        command = [*docker.command, "build", "--provenance=false",
                   "--build-arg", f"GO_IMAGE={args.toolchain}", "--build-arg", f"BASE_COMMIT={args.base}",
                   "--iidfile", str(iidfile), "--tag", f"ftw-core-repair-lab:{args.base}", str(source)]
        try:
            result = subprocess.run(command, stdin=subprocess.DEVNULL, stdout=sys.stderr,
                                    stderr=sys.stderr, timeout=JOB_SECONDS, env=docker.env)
        except (OSError, subprocess.TimeoutExpired) as exc:
            raise LabStopped("prepared_image_build_failed") from exc
        if result.returncode or not iidfile.is_file():
            raise LabStopped("prepared_image_build_failed")
        print(docker.inspect(iidfile.read_text().strip(), args.base))


def copy_patch(original, target):
    try:
        fd = os.open(original, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
        with os.fdopen(fd, "rb") as source:
            if not stat.S_ISREG(os.fstat(source.fileno()).st_mode):
                raise LabStopped("invalid_patch_file")
            data = source.read(MAX_PATCH + 1)
    except OSError as exc:
        raise LabStopped("invalid_patch_file") from exc
    if not data or len(data) > MAX_PATCH:
        raise LabStopped("patch_size_out_of_bounds")
    target.write_bytes(data)
    target.chmod(0o444)
    return hashlib.sha256(data).hexdigest()


def stage_process(docker, name, phase, deadline, *args):
    """Drain arbitrary output with a bounded tail, and trust only Docker's exit code."""
    command = [*docker.command, "exec"]
    if phase in ("build", "test"):
        command.extend(("--user", "10002:10002"))
    elif phase == "startup":
        command.extend(("--user", "10003:10003"))
    command.extend((name, "/trusted/core-repair-worker", phase, *args))
    try:
        process = subprocess.Popen(command, stdin=subprocess.DEVNULL,
                                   stdout=subprocess.PIPE, stderr=subprocess.PIPE, env=docker.env)
    except OSError as exc:
        raise LabStopped("docker_exec_unavailable") from exc
    lines = {"stdout": bytearray(), "stderr": bytearray()}
    try:
        with selectors.DefaultSelector() as streams:
            streams.register(process.stdout, selectors.EVENT_READ, "stdout")
            streams.register(process.stderr, selectors.EVENT_READ, "stderr")
            while streams.get_map():
                remaining = deadline - time.monotonic()
                if remaining <= 0:
                    raise LabStopped("time_limit")
                for key, _ in streams.select(remaining):
                    block = os.read(key.fd, 16384)
                    if not block:
                        streams.unregister(key.fileobj)
                        continue
                    tail = lines[key.data]
                    tail.extend(block)
                    if len(tail) > MAX_LOG:
                        del tail[:-MAX_LOG]
        code = process.wait(timeout=max(0.001, deadline - time.monotonic()))
    except subprocess.TimeoutExpired as exc:
        raise LabStopped("time_limit") from exc
    finally:
        if process.poll() is None:
            process.kill()
            process.wait()
        process.stdout.close()
        process.stderr.close()
    print(safe_log(lines["stderr"]), file=sys.stderr, end="")
    if phase != "startup":
        print(safe_log(lines["stdout"]), file=sys.stderr, end="")
    return code, lines["stdout"]


def run_lab(args, receipt):
    verify_base(args.base)
    if args.image is None or not IMAGE.fullmatch(args.image):
        raise LabStopped("immutable_prepared_image_required")
    docker = Docker()
    receipt["image_id"] = docker.inspect(args.image, args.base)
    with tempfile.TemporaryDirectory(prefix="ftw-core-repair-", dir="/tmp") as temp:
        inputs = Path(temp) / "input"
        inputs.mkdir(mode=0o755)
        receipt["patch_sha256"] = copy_patch(args.patch, inputs / "patch")
        archive = inputs / "base.tar"
        archive_base(args.base, archive)
        archive.chmod(0o444)
        archive_hash = hashlib.sha256()
        with archive.open("rb") as source:
            for block in iter(lambda: source.read(1024 * 1024), b""):
                archive_hash.update(block)
        receipt["base_archive_sha256"] = archive_hash.hexdigest()
        name = f"ftw-core-repair-{uuid.uuid4().hex}"
        # Docker CLI otherwise copies proxy settings from the user's config,
        # including any proxy credentials, into every new container.
        proxy_defaults = []
        for proxy_name in PROXY_NAMES:
            proxy_defaults.extend(("--env", f"{proxy_name}=", "--env", f"{proxy_name.lower()}="))
        try:
            docker.call(
                "create", "--name", name, "--label", f"{CONTAINER_JOB_LABEL}={name}",
                "--pull", "never", "--network", "none", "--read-only",
                "--user", "10001:10001", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
                "--ipc", "private", "--cpus", "2", "--memory", "2560m", "--memory-swap", "2560m",
                "--pids-limit", "128", "--no-healthcheck", "--log-driver", "none",
                "--tmpfs", "/work:rw,exec,nosuid,nodev,size=2048m,mode=1777",
                "--tmpfs", "/tmp:rw,noexec,nosuid,nodev,size=128m,mode=1777",
                "--tmpfs", "/test-tmp:rw,exec,nosuid,nodev,size=1280m,mode=0700,uid=10002,gid=10002",
                "--mount", f"type=bind,source={inputs},target=/input,readonly",
                *proxy_defaults,
                "--entrypoint", "/bin/sleep", receipt["image_id"], str(JOB_SECONDS + 30), reason="container_create_failed",
            )
            docker.call("start", name, reason="container_start_failed")
            deadline = time.monotonic() + JOB_SECONDS
            code, _ = stage_process(docker, name, "check", deadline)
            if code:
                raise LabStopped("container_limits_not_enforced")
            for phase in ("apply", "build", "startup", "test"):
                receipt.update(stage=phase, exit_code=None)
                print(f"FTW repair lab: {phase}", file=sys.stderr)
                code, output = stage_process(docker, name, phase, deadline, *([args.suite] if phase == "test" else []))
                receipt["exit_code"] = code
                if code in (125, 126, 127, 137, 143) or code < 0:
                    raise LabStopped("container_or_resource_limit")
                if code:
                    receipt.update(status="failed", reason=f"{phase}_failed")
                    if phase == "startup":
                        receipt["binary_startup_check"] = "failed"
                    return
                if phase == "startup":
                    digest = output.decode("ascii", errors="replace").strip()
                    if not SHA.fullmatch(digest):
                        raise LabStopped("candidate_hash_unavailable")
                    receipt.update(candidate_sha256=digest, binary_startup_check="passed")
            receipt.update(status="passed", stage="complete", reason=None)
        finally:
            if not docker.cleanup(name):
                print(f"Could not remove this named repair container: {name}", file=sys.stderr)
                raise LabStopped("container_cleanup_failed")


def main():
    parser = argparse.ArgumentParser(description="Build and test an FTW Core patch in a disposable local Docker container.")
    action = parser.add_mutually_exclusive_group(required=True)
    action.add_argument("--prepare", action="store_true", help="prepare and print an immutable local runner image ID")
    action.add_argument("--patch", type=Path, help="owner-selected unified diff, up to 512 KiB")
    parser.add_argument("--base", required=True, help="exact 40-character FTW Core commit available in this checkout")
    parser.add_argument("--image", help="prepared local image ID or repository pinned by SHA-256")
    parser.add_argument("--toolchain", default=GO_IMAGE, help="immutable Go toolchain image used only with --prepare")
    parser.add_argument("--suite", choices=SUITES, default="core")
    parser.add_argument("--receipt", type=Path, help="write an additional JSON receipt to a new file")
    args = parser.parse_args()
    signal.signal(signal.SIGTERM, utc_interrupt)
    signal.signal(signal.SIGINT, utc_interrupt)
    if args.prepare:
        try:
            prepare(args)
            return 0
        except LabStopped as exc:
            print(f"FTW repair lab: {exc}", file=sys.stderr)
            return 2
        except OSError:
            print("FTW repair lab: local_io_error", file=sys.stderr)
            return 2
    if args.receipt is not None and os.path.lexists(args.receipt):
        parser.error("--receipt must name a new file")
    receipt = dict(schema=1, base_commit=args.base, base_archive_sha256=None, patch_sha256=None,
                   image=args.image, image_id=None, suite=args.suite, stage="prepare", status="stopped",
                   candidate_sha256=None, binary_startup_check=None, test_packages=SUITES[args.suite], exit_code=None, reason=None,
                   started_at=utc_now(), finished_at=None)
    try:
        run_lab(args, receipt)
    except LabStopped as exc:
        receipt.update(status="stopped", reason=str(exc))
    except OSError:
        receipt.update(status="stopped", reason="local_io_error")
    finally:
        receipt["finished_at"] = utc_now()
    exit_code = {"passed": 0, "failed": 1, "stopped": 2}[receipt["status"]]
    if args.receipt is not None:
        try:
            with args.receipt.open("x", encoding="utf-8") as report:
                report.write(json.dumps(receipt, sort_keys=True) + "\n")
        except OSError:
            print("FTW repair lab: could not write the optional receipt file; the receipt follows on stdout.", file=sys.stderr)
            exit_code = 2
    print(json.dumps(receipt, sort_keys=True))
    return exit_code


if __name__ == "__main__":
    sys.exit(main())
