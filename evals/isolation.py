"""Fail-closed Darwin subprocess boundary for disposable Eval v3 samples."""

from functools import lru_cache
import json
import os
from pathlib import Path
import signal
import stat
import subprocess
import sys

_LAUNCHER = Path("/usr/bin/sandbox-exec")
_ROOT = Path(__file__).resolve().parents[1]
_PROFILE = r"""
(version 1)
(deny default)
(allow process-exec process-fork)
(allow signal (target same-sandbox))
(allow sysctl-read)
(deny sysctl-read (sysctl-name-prefix "kern.proc"))
(allow file-read-metadata (literal "/var") (literal "/private/var") (literal "/private/var/select"))
(allow file-read*
    (literal "/") (literal "/private/var/select/sh") (literal "/private/var/select/developer_dir")
    (literal "/dev/null") (literal "/dev/urandom") (literal "/dev/random")
    (subpath "/bin") (subpath "/usr/bin") (subpath "/usr/lib")
    (subpath "/usr/share") (subpath "/System/Library")
    (subpath "/private/var/db/timezone")
    (subpath (param "DEV")) (subpath (param "GOROOT")) (subpath (param "MODCACHE")))
(allow file-read* file-write* (subpath (param "WORK")) (subpath (param "CACHE")))
(deny file-read* file-write* (regex #"/[.]env([.][^/]*)?$"))
(allow file-write-data (literal "/dev/null"))
"""

# Darwin also accepts a wildcard bind for "localhost". Only explicit trusted
# fixtures may request HTTP listeners. Never enable this for model commands.
_LOOPBACK = r"""
(allow network-inbound network-bind (local tcp4 "localhost:*"))
(allow network-outbound (remote tcp4 "localhost:*"))
"""


@lru_cache(maxsize=1)
def _tools():
    # Resolve against the trusted checkout, never the model-editable module.
    def output(*args):
        return subprocess.check_output(args, cwd=_ROOT, text=True,
                                       env={**os.environ, "GOPROXY": "off"}).strip()

    go = json.loads(output("go", "env", "-json", "GOROOT", "GOMODCACHE"))
    paths = [go["GOROOT"], go["GOMODCACHE"], output("/usr/bin/xcode-select", "-p"),
             output("/usr/bin/xcrun", "--find", "clang"), output("/usr/bin/xcrun", "--show-sdk-path")]
    return tuple(Path(p).resolve(strict=True) for p in paths)


def _layout(work):
    if sys.platform != "darwin" or not _LAUNCHER.is_file():
        raise RuntimeError("Eval v3 requires Darwin sandbox-exec")
    work = Path(work).absolute()
    if work.name != "work" or work.is_symlink() or not work.is_dir():
        raise ValueError("expected a fresh sample/work directory")
    work = work.resolve(strict=True)
    cache = work.parent / ".eval-sandbox"
    for directory in (work.parent, cache):
        directory.mkdir(mode=0o700, exist_ok=True)
        attrs = directory.lstat()
        if not stat.S_ISDIR(attrs.st_mode) or attrs.st_uid != os.getuid() or attrs.st_mode & 0o077:
            raise ValueError("expected private sample directories without links")
    return work, cache


def seed_cache(work, warmed_work):
    """Clone only an explicitly trusted Go build cache into a fresh sample."""
    _, source = _layout(warmed_work)
    _, dest = _layout(work)
    source, dest = source / "go-build", dest / "go-build"
    if source.is_symlink() or not source.is_dir() or os.path.lexists(dest):
        raise ValueError("expected trusted seed and unused cache destination")
    subprocess.run(["/bin/cp", "-cR", source, dest], check=True, timeout=180)


def popen(work, command, *, cwd=None, env=None, loopback=False, **kwargs):
    work, cache = _layout(work)
    here = (work / (cwd or ".")).resolve(strict=True)
    if not here.is_relative_to(work) or not here.is_dir():
        raise ValueError("command directory must stay in sample/work")
    if kwargs.keys() - {"stdin", "stdout", "stderr", "text", "errors", "encoding", "bufsize",
                        "universal_newlines", "start_new_session"}:
        raise ValueError("unsupported sandbox process option")
    if not kwargs.pop("start_new_session", True):
        raise ValueError("sandbox requires a separate process group")
    if kwargs.get("stdin") is None:
        kwargs["stdin"] = subprocess.DEVNULL
    for stream in ("stdin", "stdout", "stderr"):
        if kwargs.get(stream) not in (None, subprocess.PIPE, subprocess.DEVNULL, subprocess.STDOUT):
            raise ValueError("only standard pipes may cross the sandbox")
    goroot, modules, developer, clang, sdk = _tools()
    paths = {"WORK": work, "CACHE": cache, "GOROOT": goroot, "MODCACHE": modules, "DEV": developer}
    clean = {
        "HOME": str(cache), "TMPDIR": str(cache), "LANG": "en_US.UTF-8",
        "PATH": f"{goroot}/bin:{developer}/usr/bin:/usr/bin:/bin",
        "CC": str(clang), "SDKROOT": str(sdk), "GOROOT": str(goroot),
        "GOPATH": str(cache / "go"), "GOCACHE": str(cache / "go-build"),
        "GOMODCACHE": str(modules), "GOENV": "off", "GOPROXY": "off",
        "GOTOOLCHAIN": "local", "GOTELEMETRY": "off", "GIT_CONFIG_NOSYSTEM": "1",
    }
    for name in ("GGO_EVAL_PROBE", "GGO_DEV_TRACE_PEERS"):
        if env and name in env:
            clean[name] = env[name]
    argv = ["/bin/sh", "-c", command] if isinstance(command, str) else list(command)
    if not argv or not os.fsdecode(argv[0]) or os.fsdecode(argv[0]).startswith("-"):
        raise ValueError("expected an executable name")
    # mkdir -p and Go inspect ancestor directory metadata before descending.
    profile = _PROFILE + (_LOOPBACK if loopback is True else "")
    ancestors = {folder for base in (work, developer, goroot, modules) for folder in base.parents}
    for i, folder in enumerate(sorted(ancestors)):
        name = f"ANCESTOR{i}"
        paths[name] = folder
        profile += f'(allow file-read-metadata (literal (param "{name}")))\n'
    flags = [f"-D{k}={v}" for k, v in paths.items()]
    return subprocess.Popen([_LAUNCHER, *flags, "-p", profile, "--", *argv],
                            cwd=here, env=clean, close_fds=True, start_new_session=True,
                            umask=0o077, **kwargs)


def run(work, command, *, cwd=None, timeout=180, capture_output=False, check=False,
        input=None, **kwargs):
    if input is not None:
        kwargs["stdin"] = subprocess.PIPE
    if capture_output:
        kwargs["stdout"] = kwargs["stderr"] = subprocess.PIPE
    with popen(work, command, cwd=cwd, **kwargs) as child:
        try:
            stdout, stderr = child.communicate(input=input, timeout=timeout)
        finally:
            try:
                os.killpg(child.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
        result = subprocess.CompletedProcess(command, child.returncode, stdout, stderr)
    if check:
        result.check_returncode()
    return result
