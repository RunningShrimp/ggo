"""Check amendment A-6 SLOC ceilings against the constitution and Go sources."""
from pathlib import Path
from subprocess import check_output

_NORMAL = 0
_LINE_COMMENT = 1
_BLOCK_COMMENT = 2
_STRING = 3
_RUNE = 4
_RAW = 5


def count_sloc(source: str) -> int:
    """Count non-blank, non-comment Go code lines (SLOC) in source text."""
    state = _NORMAL
    has_code = False
    count = 0
    i = 0
    n = len(source)
    while i < n:
        ch = source[i]
        if state == _NORMAL:
            if ch == "/" and i + 1 < n:
                nxt = source[i + 1]
                if nxt == "/":
                    state = _LINE_COMMENT
                    i += 2
                    continue
                if nxt == "*":
                    state = _BLOCK_COMMENT
                    i += 2
                    continue
            if ch == "\n":
                if has_code:
                    count += 1
                    has_code = False
            elif ch == '"':
                state = _STRING
                has_code = True
            elif ch == "'":
                state = _RUNE
                has_code = True
            elif ch == "`":
                state = _RAW
                has_code = True
            elif not ch.isspace():
                has_code = True
            i += 1
        elif state == _LINE_COMMENT:
            if ch == "\n":
                if has_code:
                    count += 1
                    has_code = False
                state = _NORMAL
            i += 1
        elif state == _BLOCK_COMMENT:
            if ch == "*" and i + 1 < n and source[i + 1] == "/":
                state = _NORMAL
                i += 2
                continue
            if ch == "\n":
                if has_code:
                    count += 1
                    has_code = False
            i += 1
        elif state == _STRING:
            if ch == "\\" and i + 1 < n and source[i + 1] != "\n":
                i += 2
                continue
            if ch == '"':
                state = _NORMAL
            elif ch == "\n":
                if has_code:
                    count += 1
                    has_code = False
                state = _NORMAL
            i += 1
        elif state == _RUNE:
            if ch == "\\" and i + 1 < n and source[i + 1] != "\n":
                i += 2
                continue
            if ch == "'":
                state = _NORMAL
            elif ch == "\n":
                if has_code:
                    count += 1
                    has_code = False
                state = _NORMAL
            i += 1
        else:  # _RAW
            if ch == "`":
                state = _NORMAL
                has_code = True
            elif ch == "\n":
                if has_code:
                    count += 1
                    has_code = False
            elif not ch.isspace():
                has_code = True
            i += 1
    if has_code:
        count += 1
    return count


def main() -> int:
    root = Path(__file__).resolve().parents[1]
    constitution = (root / "docs/sdd/constitution.md").read_text(encoding="utf-8")
    limits = {"core": 4250, "kit": 6200, "analyzer": 3050, "cmd/ggo": 3200, "testkit": 2050}
    total_limit = 18750
    failed = False
    total = 0
    for module, limit in limits.items():
        files = check_output(
            ["git", "ls-files", "-co", "--exclude-standard", "-z", "--", module],
            cwd=root,
        ).decode().split("\0")
        count = sum(
            count_sloc((root / name).read_text(encoding="utf-8", errors="replace"))
            for name in files
            if name.endswith(".go")
            and not name.endswith("_test.go")
            and not {"testdata", "evals"}.intersection(Path(name).parts)
            and (root / name).is_file()
        )
        total += count
        print(f"{module}: {count}/{limit}")
        if f"| `{module}/` | **{limit:,}** |" not in constitution:
            print(f"missing A-6 ceiling for {module}")
            failed = True
        failed |= not 0 < count <= limit
    print(f"total: {total}/{total_limit}")
    if (root / "contrib").is_dir():
        contrib_files = check_output(
            ["git", "ls-files", "-co", "--exclude-standard", "-z", "--", "contrib"],
            cwd=root,
        ).decode().split("\0")
        by_adapter: dict[str, int] = {}
        for name in contrib_files:
            if (
                name.endswith(".go")
                and not name.endswith("_test.go")
                and not {"testdata", "evals"}.intersection(Path(name).parts)
                and (root / name).is_file()
            ):
                parts = Path(name).parts
                adapter = "/".join(parts[:3])
                by_adapter[adapter] = by_adapter.get(adapter, 0) + count_sloc(
                    (root / name).read_text(encoding="utf-8", errors="replace")
                )
        contrib_total = sum(by_adapter.values())
        print(f"contrib: {contrib_total}/8300")
        if contrib_total > 8300:
            failed = True
        for adapter, count in sorted(by_adapter.items()):
            if count > 1100:
                print(f"contrib adapter over ceiling: {adapter}: {count}/1100")
                failed = True
    if failed or total > total_limit or f"| **五模块合计** | **{total_limit:,}** |" not in constitution:
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
