"""Stream go test and repeat only failed package and top-level test names at the end."""
import os
import re
import subprocess
import sys

# Avoid copying arbitrary test output, request data or subtest arguments to Actions.
TEST = re.compile(rb"^--- FAIL: ((?:Test|Example|Fuzz)[A-Za-z0-9_]*)(?:/|\s|$)")
PACKAGE = re.compile(rb"^FAIL\s+(hiops(?:/[A-Za-z0-9_.-]+)*)(?:\s|$)")


def stream(lines, output):
    names, failures = [], []
    for line in lines:
        output.write(line)
        output.flush()
        test = TEST.match(line)
        package = PACKAGE.match(line)
        if test:
            names.append(test[1].decode("ascii")[:160])
        elif package:
            failures.append((package[1].decode("ascii")[:200], names))
            names = []
    if names:
        failures.append(("包名未输出", names))
    return failures


def report(failures, status):
    rows = []
    for package, tests in failures[:20]:
        names = ", ".join(tests[:10]) or "未输出用例名，请查看该包的编译或运行日志"
        if len(tests) > 10:
            names += f"（另有 {len(tests) - 10} 项）"
        rows.append(f"{package} — {names}")
    if len(failures) > 20:
        rows.append(f"另有 {len(failures) - 20} 个失败包，详见原日志")
    if not rows:
        rows.append("未捕获到失败包名，请查看上方 Go 命令的原始错误")
    title = f"Go 测试失败（退出码 {status}）"
    print(f"\n{title}", file=sys.stderr)
    for row in rows:
        print(row, file=sys.stderr)
    if os.environ.get("GITHUB_ACTIONS") != "true":
        return
    for row in rows:
        print(f"::error title=Go 测试失败::{row}", file=sys.stderr)
    summary = os.environ.get("GITHUB_STEP_SUMMARY")
    if summary:
        try:
            with open(summary, "a", encoding="utf-8") as f:
                f.write(f"\n### {title}\n\n")
                for row in rows:
                    f.write(f"- `{row}`\n")
        except OSError:
            print("无法写入 GitHub 步骤摘要，请查看日志末尾。", file=sys.stderr)


def main():
    with subprocess.Popen(["go", "test", *sys.argv[1:]], stdout=subprocess.PIPE,
                          stderr=subprocess.STDOUT) as proc:
        failures = stream(proc.stdout, sys.stdout.buffer)
        status = proc.wait()
    if status:
        report(failures, status)
    return status if status >= 0 else 128 - status


if __name__ == "__main__":
    sys.exit(main())
