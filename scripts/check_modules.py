"""Guard release requirements and verify each module outside the workspace."""
import argparse
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parents[1]
GGO = "github.com/RunningShrimp/ggo"


def prepare(modules, workspace, version):
    # Use go mod edit so unrelated dependencies and directives survive unchanged.
    pins = {}
    for name, (path, info) in modules.items():
        siblings = {r["Path"] for r in info.get("Require") or [] if r["Path"] in modules}
        if any(path.rglob("spitest_test.go")) and name != GGO + "/testkit":
            siblings.add(GGO + "/testkit")
        if not siblings:
            continue
        changes = []
        for dep in sorted(siblings):
            changes.extend([f"-require={dep}@{version}", f"-dropreplace={dep}"])
            pins[dep] = modules[dep][0].relative_to(ROOT)
        subprocess.run(["go", "mod", "edit", *changes], cwd=path, check=True,
                       env=dict(os.environ, GOWORK="off"))
    changes = []
    for pin in workspace.get("Replace") or []:
        old = pin["Old"]
        if old["Path"] in modules and old.get("Version") != version:
            old_version = "@" + old["Version"] if old.get("Version") else ""
            changes.append(f"-dropreplace={old['Path']}{old_version}")
    changes.extend(f"-replace={dep}@{version}=./{path}" for dep, path in pins.items())
    subprocess.run(["go", "work", "edit", *changes], cwd=ROOT, check=True)


def inspect(kind, cwd):
    return json.loads(subprocess.check_output(["go", kind, "edit", "-json"], cwd=cwd))


def validate(modules, version):
    problems = []
    for name, (path, info) in modules.items():
        deps = {item["Path"]: item["Version"] for item in info.get("Require") or []}
        for item in info.get("Replace") or []:
            if not item["New"].get("Version") or item["Old"]["Path"] in modules:
                problems.append(f"{name}: replace {item['Old']['Path']}")
        for dep, actual in deps.items():
            if dep in modules and actual != version:
                problems.append(f"{name}: {dep} {actual}")
        if any(path.rglob("spitest_test.go")) and name != GGO + "/testkit" and GGO + "/testkit" not in deps:
            problems.append(f"{name}: missing testkit")
    if problems:
        raise SystemExit("\n".join(problems))
    print(f"release requirements: {len(modules)} modules OK", flush=True)


def verify(modules, version, published, tmp):
    # CLI and MCP tests load examples via go/packages in a different module.
    # -modfile is not inherited there. Give each module its own private go.mod.
    paths = {name: path for name, (path, _) in modules.items()}
    if not published:
        tree = tmp / "src"
        files = subprocess.check_output(["git", "ls-files", "-co", "--exclude-standard", "-z"],
                                        cwd=ROOT).decode().split("\0")
        for rel in files:
            if not rel or not (ROOT / rel).is_file():
                continue
            (tree / rel).parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(ROOT / rel, tree / rel, follow_symlinks=False)
        paths = {name: tree / path.relative_to(ROOT) for name, path in paths.items()}
        for name, path in paths.items():
            pins = [f"-replace={dep}@{version}={directory}" for dep, directory in paths.items() if dep != name]
            subprocess.run(["go", "mod", "edit", *pins], cwd=path, check=True,
                           env=dict(os.environ, GOWORK="off"))

    for name, path in paths.items():
        standalone(name, path, tmp)


def standalone(name, path, tmp):
    print(f"--- GOWORK=off {name} ---", flush=True)

    def go(cmd, *args, capture=False):
        return subprocess.run(["go", cmd, "-mod=readonly", *args], cwd=path, check=True, text=True,
                              stdout=subprocess.PIPE if capture else None,
                              env=dict(os.environ, GOWORK="off")).stdout

    if not name.endswith("/nacos") and not name.startswith(GGO + "/examples"):
        graph = go("list", "-m", "all", capture=True)
        for line in graph.splitlines():
            if line.startswith(("google.golang.org/genproto v0.0.0-2019", "github.com/tjfoc/gmsm ")):
                raise SystemExit(f"{name}: unexpected Nacos dependency {line}")
    packages = go("list", "-f", "{{.Name}}", "./...", capture=True)
    output = ["-o", str(tmp) + "/"] if "main" in packages.splitlines() else []
    go("build", *output, "./...")
    go("test", "-race", "-count=1", "./...")


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--prepare", metavar="VERSION")
    parser.add_argument("--standalone", action="store_true")
    parser.add_argument("--published", action="store_true", help="require real module versions after publication")
    args = parser.parse_args()
    modules = {}
    workspace = inspect("work", ROOT)
    for entry in workspace["Use"]:
        path = ROOT / entry["DiskPath"]
        info = inspect("mod", path)
        modules[info["Module"]["Path"]] = (path, info)
    if args.prepare:
        prepare(modules, workspace, args.prepare)
        raise SystemExit(0)
    # kit and every other module must agree on the release of core.
    kit = modules[GGO + "/kit"][1]
    version = next(r["Version"] for r in kit["Require"] if r["Path"] == GGO + "/core")
    if not version.startswith(("v1.", "v2.")):
        raise SystemExit(f"expected a 1.x or 2.x release, got {version}")
    validate(modules, version)
    if args.standalone or args.published:
        with tempfile.TemporaryDirectory() as tmp:
            verify(modules, version, args.published, Path(tmp))
        print(f"GOWORK=off PASS {len(modules)} modules")
