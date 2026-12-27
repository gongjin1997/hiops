"""Print the Go test packages of one CI shard.

From backend/: python3 -B ../scripts/ci_shard.py --shard I/N [--timings FILE] [--whole] [PATTERN ...]

Lists packages with `go list` (default pattern ./...) and splits them into N
shards: longest package first, each onto the shard with the least total time
so far. Durations come from the timings file (seconds per package, taken from
GitHub runs). A package without test files weighs NO_TEST_SECONDS; a package
missing from the file weighs DEFAULT_SECONDS. Prints shard I (1-based), heaviest first, one
import path per line. Every package lands in exactly one shard, and every CI
job computes the same split from the same commit.

A package listed under "split" in the timings file is cut into that many
parts by top-level test name, each weighing its share of the package. A part
prints as IMPORT_PATH@K/M; scripts/ci_go_test.py runs parts 1..M-1 with -run
(their own tests) and part M with -skip (every test of the other parts), so a
test the name scan misses still runs once. --whole prints part 1 as the bare
import path and drops the other parts, for runs that pass no per-package flags
(scripts/ci --quick).
"""
import json
import re
import subprocess
import sys
from pathlib import Path

DEFAULT_SECONDS = 10.0
# A package without test files still costs a database, a compile and a drop
# (about 0.5-2 s each on GitHub). A small weight spreads them over the shards.
NO_TEST_SECONDS = 1.0
TIMINGS = Path(__file__).with_name("ci_go_timings.json")
LIST_FORMAT = "{{.ImportPath}} {{len .TestGoFiles}} {{len .XTestGoFiles}}"


def parse_shard(raw):
    parts = raw.split("/")
    if len(parts) != 2 or not all(p.isdigit() for p in parts):
        raise ValueError(f"分片要写成 I/N，例如 1/3：{raw!r}")
    index, total = int(parts[0]), int(parts[1])
    if not 1 <= index <= total:
        raise ValueError(f"分片序号要在 1 到 {total} 之间：{raw!r}")
    return index, total


def _seconds(path, where, table):
    if not isinstance(table, dict):
        raise ValueError(f"{path} 的 {where} 要是对象")
    for name, value in table.items():
        if not isinstance(value, (int, float)) or isinstance(value, bool) or value < 0:
            raise ValueError(f"{path} 里 {name} 的耗时不是非负数：{value!r}")
    return table


def load_table(path):
    """Return (seconds, split, tests) from the timings file.

    seconds: {package: seconds}; split: {package: parts >= 2};
    tests: {package: {top-level test: seconds}}, optional weights for parts.
    """
    data = json.loads(Path(path).read_text(encoding="utf-8"))
    if not isinstance(data, dict) or not isinstance(data.get("seconds"), dict):
        raise ValueError(f"{path} 缺少 seconds 对象")
    seconds = _seconds(path, "seconds", data["seconds"])
    split = data.get("split", {})
    if not isinstance(split, dict):
        raise ValueError(f"{path} 的 split 要是对象")
    for pkg, parts in split.items():
        if not isinstance(parts, int) or isinstance(parts, bool) or not 2 <= parts <= 16:
            raise ValueError(f"{path} 里 {pkg} 的拆分份数要是 2 到 16 的整数：{parts!r}")
    tests = data.get("tests", {})
    if not isinstance(tests, dict):
        raise ValueError(f"{path} 的 tests 要是对象")
    for pkg, table in tests.items():
        _seconds(path, f"tests.{pkg}", table)
    return seconds, split, tests


def load_timings(path):
    return load_table(path)[0]


# Top-level functions go test runs: TestXxx, FuzzXxx and ExampleXxx, where the
# character after the prefix is not lower case (Go's own rule). TestMain is setup.
TOP_LEVEL = re.compile(r"^func\s+((Test|Fuzz|Example)\w*)\s*\(", re.M)


def test_names(sources):
    """Top-level test names declared in the given Go source texts, sorted."""
    names = set()
    for text in sources:
        for match in TOP_LEVEL.finditer(text):
            name, prefix = match.group(1), match.group(2)
            rest = name[len(prefix):]
            if name != "TestMain" and (not rest or not rest[0].islower()):
                names.add(name)
    return sorted(names)


def partition(names, parts, weights=None):
    """Split test names into parts: heaviest first onto the lightest part.

    Unknown tests weigh the average of the known ones (1 when none is known).
    Returns name lists sorted by name; the same input always gives the same split.
    """
    weights = weights or {}
    known = [float(weights[n]) for n in names if n in weights]
    default = sum(known) / len(known) if known else 1.0

    def weight(name):
        return float(weights.get(name, default))

    groups = [[] for _ in range(parts)]
    sums = [0.0] * parts
    for name in sorted(set(names), key=lambda n: (-weight(n), n)):
        k = min(range(parts), key=lambda i: (sums[i], len(groups[i]), i))
        groups[k].append(name)
        sums[k] += weight(name)
    return [sorted(g) for g in groups]


def part_flags(names, index, parts, weights=None):
    """go test flags that run part index (1-based) of parts."""
    groups = partition(names, parts, weights)
    if index < parts:
        mine = groups[index - 1]
        return ["-run", "^(?:" + "|".join(mine) + ")$" if mine else "^$"]
    others = [n for g in groups[:-1] for n in g]
    return ["-skip", "^(?:" + "|".join(others) + ")$"] if others else []


PART = re.compile(r"^(?P<pkg>[^@\s]+)@(?P<index>[1-9][0-9]*)/(?P<parts>[1-9][0-9]*)$")


def parse_unit(unit):
    """Split IMPORT_PATH@K/M into (path, K, M); a bare path gives (path, None, None)."""
    match = PART.match(unit)
    if not match:
        if "@" in unit:
            raise ValueError(f"拆分的包要写成 包路径@K/M：{unit!r}")
        return unit, None, None
    index, parts = int(match["index"]), int(match["parts"])
    if not 1 <= index <= parts or parts < 2:
        raise ValueError(f"拆分序号要在 1 到 {parts} 之间，且至少拆两份：{unit!r}")
    return match["pkg"], index, parts


def units(packages, split):
    """Expand split packages ({path: has_tests}) into IMPORT_PATH@K/M units."""
    out = {}
    for path, has_tests in packages.items():
        parts = split.get(path) if has_tests else None
        if parts:
            for k in range(1, parts + 1):
                out[f"{path}@{k}/{parts}"] = True
        else:
            out[path] = has_tests
    return out


def parse_go_list(text):
    """Map each import path to whether it has test files."""
    packages = {}
    for line in text.splitlines():
        fields = line.split()
        if len(fields) != 3:
            raise ValueError(f"无法解析 go list 输出：{line!r}")
        packages[fields[0]] = int(fields[1]) + int(fields[2]) > 0
    if not packages:
        raise ValueError("go list 没有列出任何包")
    return packages


def assign(packages, timings, total, default=DEFAULT_SECONDS):
    """Split packages ({path: has_tests}) into total shards.

    A part IMPORT_PATH@K/M weighs 1/M of its package. Returns (shards, sums):
    shards[k] lists import paths heaviest first and sums[k] is the shard's
    estimated seconds.
    """

    def weight(path):
        if not packages[path]:
            return NO_TEST_SECONDS
        pkg, _, parts = parse_unit(path)
        return float(timings.get(pkg, default)) / (parts or 1)

    shards = [[] for _ in range(total)]
    sums = [0.0] * total
    for path in sorted(packages, key=lambda p: (-weight(p), p)):
        k = min(range(total), key=lambda i: (sums[i], len(shards[i]), i))
        shards[k].append(path)
        sums[k] += weight(path)
    return shards, sums


def main(argv):
    shard = None
    timings_path = TIMINGS
    whole = False
    patterns = []
    args = list(argv[1:])
    while args:
        arg = args.pop(0)
        if arg == "--shard" and args:
            shard = args.pop(0)
        elif arg.startswith("--shard="):
            shard = arg.split("=", 1)[1]
        elif arg == "--timings" and args:
            timings_path = args.pop(0)
        elif arg.startswith("--timings="):
            timings_path = arg.split("=", 1)[1]
        elif arg == "--whole":
            whole = True
        elif arg.startswith("-"):
            print(f"未知参数：{arg}", file=sys.stderr)
            return 2
        else:
            patterns.append(arg)
    if shard is None:
        print(__doc__.strip().splitlines()[2], file=sys.stderr)
        return 2
    try:
        index, total = parse_shard(shard)
        timings, split, _ = load_table(timings_path)
        listed = subprocess.run(
            ["go", "list", "-f", LIST_FORMAT, "--", *(patterns or ["./..."])],
            capture_output=True, text=True, check=False,
        )
        if listed.returncode != 0:
            raise ValueError(f"go list 失败（退出码 {listed.returncode}）：{listed.stderr.strip()}")
        packages = units(parse_go_list(listed.stdout), split)
    except (OSError, ValueError) as exc:
        print(f"ci_shard: {exc}", file=sys.stderr)
        return 2
    shards, sums = assign(packages, timings, total)
    mine = shards[index - 1]
    if whole:
        # Whole packages: part 1 stands for its package, the other parts go.
        mine = [parse_unit(p)[0] for p in mine if parse_unit(p)[1] in (None, 1)]
    for path in mine:
        print(path)
    tested = sum(1 for p in mine if packages.get(p, True))
    print(
        f"分片 {index}/{total}：{len(mine)} 个包（{tested} 个有测试），按记录估计 {sums[index - 1]:.0f} 秒；"
        f"各分片估计 {', '.join(f'{s:.0f}' for s in sums)} 秒",
        file=sys.stderr,
    )
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
