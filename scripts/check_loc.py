"""Check amendment A-4 against the constitution and physical Go lines."""
from pathlib import Path
from subprocess import check_output

root = Path(__file__).resolve().parents[1]
constitution = (root / "docs/sdd/constitution.md").read_text()
limits = {"core": 3800, "kit": 4500, "analyzer": 1950, "cmd/ggo": 4000, "testkit": 1150}
total_limit = 15400
failed = False
total = 0
for module, limit in limits.items():
    files = check_output(["git", "ls-files", "-co", "--exclude-standard", "-z", "--", module], cwd=root).decode().split("\0")
    count = sum(
        len((root / name).read_bytes().splitlines()) for name in files
        if name.endswith(".go") and not name.endswith("_test.go")
        and not {"testdata", "evals"}.intersection(Path(name).parts)
    )
    total += count
    print(f"{module}: {count}/{limit}")
    if f"| `{module}/` | **{limit:,}** |" not in constitution:
        print(f"missing A-4 ceiling for {module}")
        failed = True
    failed |= not 0 < count <= limit
print(f"total: {total}/{total_limit}")
if failed or total > total_limit or f"| **五模块合计** | **{total_limit:,}** |" not in constitution:
    raise SystemExit(1)
