"""Print the Go test packages of one CI shard.

Usage: python3 -B scripts/ci_shard.py --shard I/N [--timings FILE] [PATTERN ...]

Lists packages with `go list` (default pattern ./...) and splits them into N
shards: longest package first, each onto the shard with the least total time
so far. Durations come from the timings file (seconds per package, taken from
GitHub runs). A package without test files weighs NO_TEST_SECONDS; a package
missing from the file weighs DEFAULT_SECONDS. Prints shard I (1-based), heaviest first, one
import path per line. Every package lands in exactly one shard, and every CI
job computes the same split from the same commit.
"""
import json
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


def load_timings(path):
    data = json.loads(Path(path).read_text(encoding="utf-8"))
    seconds = data.get("seconds") if isinstance(data, dict) else None
    if not isinstance(seconds, dict):
        raise ValueError(f"{path} 缺少 seconds 对象")
    for pkg, value in seconds.items():
        if not isinstance(value, (int, float)) or isinstance(value, bool) or value < 0:
            raise ValueError(f"{path} 里 {pkg} 的耗时不是非负数：{value!r}")
    return seconds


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

    Returns (shards, sums): shards[k] lists import paths heaviest first and
    sums[k] is the shard's estimated seconds.
    """

    def weight(path):
        if not packages[path]:
            return NO_TEST_SECONDS
        return float(timings.get(path, default))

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
        timings = load_timings(timings_path)
        listed = subprocess.run(
            ["go", "list", "-f", LIST_FORMAT, "--", *(patterns or ["./..."])],
            capture_output=True, text=True, check=False,
        )
        if listed.returncode != 0:
            raise ValueError(f"go list 失败（退出码 {listed.returncode}）：{listed.stderr.strip()}")
        packages = parse_go_list(listed.stdout)
    except (OSError, ValueError) as exc:
        print(f"ci_shard: {exc}", file=sys.stderr)
        return 2
    shards, sums = assign(packages, timings, total)
    mine = shards[index - 1]
    for path in mine:
        print(path)
    tested = sum(1 for p in mine if packages[p])
    print(
        f"分片 {index}/{total}：{len(mine)} 个包（{tested} 个有测试），按记录估计 {sums[index - 1]:.0f} 秒；"
        f"各分片估计 {', '.join(f'{s:.0f}' for s in sums)} 秒",
        file=sys.stderr,
    )
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
