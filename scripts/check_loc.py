"""Check amendment A-1 against the constitution and tracked physical Go lines."""
from pathlib import Path
from subprocess import check_output

root = Path(__file__).resolve().parents[1]
constitution = (root / "docs/sdd/constitution.md").read_text()
limits = {"core": 3400, "kit": 3300, "analyzer": 1600, "cmd/ggo": 2400, "testkit": 950}
failed = False
total = 0
for module, limit in limits.items():
    files = check_output(["git", "ls-files", "-z", "--", module], cwd=root).decode().split("\0")
    count = sum(
        len((root / name).read_bytes().splitlines()) for name in files
        if name.endswith(".go") and not name.endswith("_test.go")
        and not {"testdata", "evals"}.intersection(Path(name).parts)
    )
    total += count
    print(f"{module}: {count}/{limit}")
    if f"| `{module}/` | **{limit:,}** |" not in constitution:
        print(f"missing A-1 ceiling for {module}")
        failed = True
    failed |= not 0 < count <= limit
print(f"total: {total}/11650")
if failed or total > 11650 or "| **五模块合计** | **11,650** |" not in constitution:
    raise SystemExit(1)
