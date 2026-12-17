"""Stream go test and repeat only failed package and top-level test names at the end.

Supports two modes:
1. Default pass-through mode (used by ./scripts/ci --quick and direct invocations):
   runs a single `go test` subprocess and streams its output unchanged.
2. Isolated per-package empty-DB mode (used by ./scripts/ci with its own disposable PG16):
   enumerates all packages with `go list`, orders heavy packages first without dropping
   or skipping any package, runs up to 2 packages concurrently each against an owned
   empty database with all 3 HIOPS_TEST_* DSNs aligned, preserves per-package -p 1,
   streams each package atomically without line interleaving, reaps child process groups
   before DB cleanup on signal/error, and fails if any residual DB remains.
   A pattern IMPORT_PATH@K/M (from scripts/ci_shard.py) runs part K of M of a split
   package with its own empty database: -run for parts 1..M-1, -skip for part M.
"""
import json
import os
from pathlib import Path
import queue
import re
import signal
import subprocess
import sys
import tempfile
import threading
import time

import ci_shard
from ci_pg_isolation import (
    DisposablePGManager,
    IsolationError,
    redact_output_line_bytes,
    redact_secrets,
    redact_secrets_bytes,
    validate_run_config,
)

# Avoid copying arbitrary test output, request data or subtest arguments to Actions.
TEST = re.compile(rb"^--- FAIL: ((?:Test|Example|Fuzz)[A-Za-z0-9_]*)(?:/|\s|$)")
PACKAGE = re.compile(rb"^FAIL\s+(hiops(?:/[A-Za-z0-9_.-]+)*)(?:\s|$)")
TOP_PASS = re.compile(rb"^--- PASS: ((?:Test|Example|Fuzz)[A-Za-z0-9_]*)(?:\s|$)")
TOP_SKIP = re.compile(rb"^--- SKIP: ((?:Test|Example|Fuzz)[A-Za-z0-9_]*)(?:\s|$)")
SUB_PASS = re.compile(rb"^[ \t]+--- PASS: ")
SUB_FAIL = re.compile(rb"^[ \t]+--- FAIL: ")
SUB_SKIP = re.compile(rb"^[ \t]+--- SKIP: ")
NO_TEST = re.compile(rb"^\?\s+\S+\s+\[no test files\]")
BUILD_FAIL = re.compile(rb"^FAIL\s+\S+\s+\[(?:build|setup) failed\]")

# Heavy-first ordering priority (ordering ONLY; never adds or drops packages).
HEAVY_PACKAGE_PRIORITY = {
    "hiops/internal/app/test": 1,
    "hiops/internal/deploy/api/test": 2,
    "hiops/internal/delivery/workflow/test": 3,
    "hiops/internal/ops/jobsapi/test": 4,
    "hiops/internal/delivery/version/test": 5,
    "hiops/internal/app": 6,
    "hiops/internal/configcenter/test": 7,
    "hiops/internal/cmdb/catalog/test": 8,
    "hiops/internal/observe/test": 9,
    "hiops/internal/gateway/test": 10,
    "hiops/internal/environment/test": 11,
    "hiops/internal/delivery/k8s/test": 12,
    "hiops/internal/delivery/site/test": 13,
    "hiops/internal/cmdb/host/test": 14,
    "hiops/internal/delivery/parameter/test": 15,
    "hiops/internal/upgrade/test": 16,
    "hiops/cmd/hiops/cli/test": 17,
}

# Go test flags that consume the following argv item as their value.
GO_FLAGS_WITH_ARG = {
    "-p", "-count", "-timeout", "-run", "-skip", "-mod", "-tags", "-cpu",
    "-parallel", "-bench", "-benchtime", "-fuzz", "-fuzztime", "-fuzzminimizetime",
    "-coverprofile", "-covermode", "-coverpkg", "-exec", "-ldflags", "-gcflags",
    "-asmflags", "-gccgoflags", "-o", "-outputdir", "-blockprofile",
    "-blockprofilerate", "-cpuprofile", "-memprofile", "-memprofilerate",
    "-mutexprofile", "-mutexprofilefraction", "-trace", "-vet", "-shuffle",
    "-list", "-C",
}
GO_LIST_BUILD_FLAGS_WITH_ARG = {"-mod", "-tags", "-C"}
GO_LIST_BUILD_BOOL_FLAGS = {"-race"}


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


def parse_cli_args(argv):
    """Split optional leading isolated-PG wrapper flags from go test arguments."""
    isolated_opts = {}
    i = 0
    opt_names = {
        "--isolated-pg-workers": "workers",
        "--pg-container-id": "container_id",
        "--pg-run-id": "run_id",
        "--pg-owner": "owner",
        "--pg-addr": "pg_addr",
        "--audit-json": "audit_json",
        "--pkg-hard-timeout": "pkg_hard_timeout",
    }
    while i < len(argv):
        arg = argv[i]
        if arg == "--":
            i += 1
            break
        key = None
        val = None
        if arg in opt_names:
            key = opt_names[arg]
            if i + 1 >= len(argv):
                raise IsolationError(f"参数 {arg} 缺少取值")
            val = argv[i + 1]
            i += 2
        elif "=" in arg and arg.split("=", 1)[0] in opt_names:
            flag, val = arg.split("=", 1)
            key = opt_names[flag]
            i += 1
        else:
            break
        isolated_opts[key] = val
    return isolated_opts, argv[i:]


def split_go_test_args(go_args):
    """Split go test flags from package patterns and enforce per-package -p 1."""
    flags = []
    list_flags = []
    patterns = []
    p_value = None
    i = 0
    after_double_dash = False
    while i < len(go_args):
        arg = go_args[i]
        if after_double_dash:
            patterns.append(arg)
            i += 1
            continue
        if arg == "--":
            after_double_dash = True
            i += 1
            continue
        if arg.startswith("-"):
            if "=" in arg:
                flag_name, flag_val = arg.split("=", 1)
                if flag_name == "-p":
                    p_value = flag_val
                flags.append(arg)
                if flag_name in GO_LIST_BUILD_FLAGS_WITH_ARG:
                    list_flags.append(arg)
                i += 1
            elif arg in GO_FLAGS_WITH_ARG:
                if i + 1 >= len(go_args):
                    raise IsolationError(f"go test 参数 {arg} 缺少取值")
                flag_val = go_args[i + 1]
                if arg == "-p":
                    p_value = flag_val
                flags.extend([arg, flag_val])
                if arg in GO_LIST_BUILD_FLAGS_WITH_ARG:
                    list_flags.extend([arg, flag_val])
                i += 2
            else:
                flags.append(arg)
                if arg in GO_LIST_BUILD_BOOL_FLAGS:
                    list_flags.append(arg)
                i += 1
        else:
            patterns.append(arg)
            i += 1

    if p_value is not None and p_value != "1":
        raise IsolationError(f"隔离模式下单包内必须保持 -p 1，拒绝 -p {p_value}")
    if p_value is None:
        flags = ["-p", "1", *flags]
    if not patterns:
        patterns = ["."]
    return flags, list_flags, patterns


def parse_go_duration_seconds(raw):
    """Parse common Go duration strings (e.g. '20m', '1h30m', '90s') into seconds, or None."""
    if not raw or raw == "0":
        return None
    total = 0.0
    pos = 0
    for m in re.finditer(r"(\d+(?:\.\d+)?)(ns|us|µs|ms|s|m|h)", raw):
        if m.start() != pos:
            return None
        val = float(m.group(1))
        unit = m.group(2)
        scale = {"ns": 1e-9, "us": 1e-6, "µs": 1e-6, "ms": 1e-3, "s": 1.0, "m": 60.0, "h": 3600.0}[unit]
        total += val * scale
        pos = m.end()
    if pos != len(raw) or total <= 0:
        return None
    return total


def extract_go_timeout_seconds(go_flags):
    for idx, arg in enumerate(go_flags):
        if arg.startswith("-timeout="):
            return parse_go_duration_seconds(arg.split("=", 1)[1])
        if arg == "-timeout" and idx + 1 < len(go_flags):
            return parse_go_duration_seconds(go_flags[idx + 1])
    return None


def has_verbose_or_json_flag(go_flags):
    is_json = False
    is_verbose = False
    for f in go_flags:
        if f in ("-json", "-test.json") or f.startswith("-json=") or f.startswith("-test.json="):
            if not f.endswith("=false"):
                is_json = True
        if f in ("-v", "-test.v") or f.startswith("-v=") or f.startswith("-test.v="):
            if not f.endswith("=false"):
                is_verbose = True
    return is_verbose, is_json


def enumerate_packages(list_flags, patterns, manager=None, stop_event=None):
    """Enumerate complete package list via `go list` without dropping any package.

    Keeps stdout (package import paths) strictly separate from stderr (diagnostics
    such as unmatched-pattern warnings) so Go warnings are never treated as packages.
    When manager and stop_event are provided, runs `go list` in its own registered
    process group so signals during enumeration reap the entire group cleanly.
    """
    cmd = ["go", "list", *list_flags, "--", *patterns]
    if manager is None or stop_event is None:
        res = subprocess.run(cmd, capture_output=True, text=True, check=False)
        rc, out_text, err_text = res.returncode, res.stdout, res.stderr
    else:
        with tempfile.TemporaryFile() as out_f, tempfile.TemporaryFile() as err_f:
            proc = manager.spawn_process(
                cmd, dict(os.environ), out_f, "<go-list>", stderr_file=err_f
            )
            if proc is None:
                return []
            try:
                while proc.poll() is None:
                    if stop_event.is_set():
                        manager.reap_process(proc, grace_seconds=2.0)
                        return []
                    time.sleep(0.05)
                rc = proc.wait()
            finally:
                manager.ensure_group_clean_after_exit(proc, grace_seconds=2.0)
            if stop_event.is_set():
                return []
            out_f.seek(0)
            err_f.seek(0)
            out_text = out_f.read().decode("utf-8", errors="replace")
            err_text = err_f.read().decode("utf-8", errors="replace")
    if rc != 0:
        detail = redact_secrets((err_text or out_text).strip())
        raise IsolationError(f"go list 枚举测试包失败（退出码 {rc}）: {detail}")
    if err_text:
        safe_err = redact_secrets(err_text)
        sys.stderr.write(safe_err if safe_err.endswith("\n") else safe_err + "\n")
        sys.stderr.flush()
    pkgs = []
    seen = set()
    for line in out_text.splitlines():
        pkg = line.strip()
        if pkg and pkg not in seen:
            seen.add(pkg)
            pkgs.append(pkg)
    if not pkgs:
        raise IsolationError("go list 未枚举到任何包")
    return pkgs


def split_part_patterns(patterns):
    """Strip IMPORT_PATH@K/M units to their packages.

    Returns (patterns for go list, {package: [units in given order]}).
    """
    plain, parts, bare = [], {}, set()
    for pattern in patterns:
        try:
            pkg, _, total = ci_shard.parse_unit(pattern)
        except ValueError as exc:
            raise IsolationError(str(exc)) from exc
        if total is None:
            bare.add(pattern)
            if pattern not in plain:
                plain.append(pattern)
            continue
        units = parts.setdefault(pkg, [])
        if units and ci_shard.parse_unit(units[0])[2] != total:
            raise IsolationError(f"同一个包的拆分份数不一致：{pkg}")
        if pattern not in units:
            units.append(pattern)
        if pkg not in plain:
            plain.append(pkg)
    both = sorted(bare & set(parts))
    if both:
        raise IsolationError(f"包不能既整包运行又分份运行：{', '.join(both)}")
    return plain, parts


def part_filters(parts, list_flags):
    """go test flags of every IMPORT_PATH@K/M unit, from the package's test sources."""
    if not parts:
        return {}
    try:
        _, _, weights = ci_shard.load_table(ci_shard.TIMINGS)
    except (OSError, ValueError) as exc:
        raise IsolationError(f"读取测试耗时表失败: {exc}") from exc
    fmt = '{{.ImportPath}}\t{{.Dir}}\t{{join .TestGoFiles ","}}\t{{join .XTestGoFiles ","}}'
    res = subprocess.run(
        ["go", "list", *list_flags, "-f", fmt, "--", *parts],
        capture_output=True, text=True, check=False,
    )
    if res.returncode != 0:
        raise IsolationError(f"go list 读取拆分包的测试文件失败（退出码 {res.returncode}）: {redact_secrets(res.stderr.strip())}")
    flags = {}
    for line in res.stdout.splitlines():
        fields = line.split("\t")
        if len(fields) != 4 or fields[0] not in parts:
            raise IsolationError(f"无法解析 go list 输出：{line!r}")
        pkg, directory, files, xfiles = fields
        sources = []
        for name in (files + "," + xfiles).split(","):
            if name:
                sources.append(Path(directory, name).read_text(encoding="utf-8", errors="replace"))
        names = ci_shard.test_names(sources)
        for unit in parts[pkg]:
            _, index, total = ci_shard.parse_unit(unit)
            flags[unit] = ci_shard.part_flags(names, index, total, weights.get(pkg))
    missing = [u for units in parts.values() for u in units if u not in flags]
    if missing:
        raise IsolationError(f"拆分包没有读到测试文件：{', '.join(missing)}")
    return flags


def order_packages_heavy_first(packages):
    """Stable heavy-first sort: reorders ONLY, preserving exact enumerated set."""
    indexed = list(enumerate(packages))
    indexed.sort(key=lambda item: (HEAVY_PACKAGE_PRIORITY.get(item[1].split("@", 1)[0], 10_000), item[0]))
    ordered = [pkg for _, pkg in indexed]
    if len(ordered) != len(packages) or set(ordered) != set(packages):
        raise IsolationError("重包排序前后包集合不一致")
    return ordered


def parse_package_log(
    log_path,
    expected_pkg,
    exit_code,
    verbose_enabled=False,
    json_enabled=False,
    stderr_path=None,
):
    """Parse one package's complete output without interleaving across workers.

    Accurately distinguishes observed zero skips (-v or -json enabled) from
    unobservable skips (default non-verbose passing output, reported as None).
    """
    fail_names = []
    top_pass = 0
    top_skip = 0
    sub_pass = 0
    sub_fail = 0
    sub_skip = 0
    no_test_files = False
    build_failed = False
    failures = []

    if json_enabled:
        seen_top_fail = []
        with open(log_path, "rb") as f:
            for raw in f:
                try:
                    ev = json.loads(raw.decode("utf-8", errors="replace"))
                except json.JSONDecodeError:
                    if BUILD_FAIL.match(raw):
                        build_failed = True
                    continue
                if not isinstance(ev, dict):
                    continue
                action = ev.get("Action")
                test_name = ev.get("Test") or ""
                output = ev.get("Output") or ""
                if action == "output" and "[no test files]" in output:
                    no_test_files = True
                if action == "output" and ("[build failed]" in output or "[setup failed]" in output):
                    build_failed = True
                if test_name:
                    is_sub = "/" in test_name
                    if action == "pass":
                        if is_sub:
                            sub_pass += 1
                        else:
                            top_pass += 1
                    elif action == "skip":
                        if is_sub:
                            sub_skip += 1
                        else:
                            top_skip += 1
                    elif action == "fail":
                        if is_sub:
                            sub_fail += 1
                        else:
                            top_key = test_name.split("/", 1)[0][:160]
                            if top_key not in seen_top_fail:
                                seen_top_fail.append(top_key)
                elif action == "fail":
                    pkg_name = (ev.get("Package") or expected_pkg)[:200]
                    failures.append((pkg_name, list(seen_top_fail)))
                    seen_top_fail = []
        if stderr_path and Path(stderr_path).exists():
            with open(stderr_path, "rb") as ef:
                for raw in ef:
                    if BUILD_FAIL.match(raw):
                        build_failed = True
        if exit_code != 0 and not failures:
            failures.append((expected_pkg[:200], list(seen_top_fail)))
    else:
        with open(log_path, "rb") as f:
            for line in f:
                m_fail = TEST.match(line)
                if m_fail:
                    fail_names.append(m_fail[1].decode("ascii")[:160])
                    continue
                if TOP_PASS.match(line):
                    top_pass += 1
                    continue
                if TOP_SKIP.match(line):
                    top_skip += 1
                    continue
                if SUB_PASS.match(line):
                    sub_pass += 1
                    continue
                if SUB_FAIL.match(line):
                    sub_fail += 1
                    continue
                if SUB_SKIP.match(line):
                    sub_skip += 1
                    continue
                if NO_TEST.match(line):
                    no_test_files = True
                if BUILD_FAIL.match(line):
                    build_failed = True
                m_pkg = PACKAGE.match(line)
                if m_pkg:
                    failures.append((m_pkg[1].decode("ascii")[:200], list(fail_names)))
                    fail_names = []

        if exit_code != 0:
            if fail_names:
                failures.append((expected_pkg[:200], list(fail_names)))
            elif not failures:
                failures.append((expected_pkg[:200], []))

    status_label = "ok"
    if exit_code != 0:
        if exit_code >= 128:
            status_label = "signal"
        elif build_failed:
            status_label = "build_failed"
        else:
            status_label = "FAIL"
    elif no_test_files:
        status_label = "no_test_files"

    observable = bool(verbose_enabled or json_enabled or no_test_files)
    reported_top_skip = top_skip if (observable or top_skip > 0) else None
    reported_sub_skip = sub_skip if (observable or sub_skip > 0) else None

    return {
        "package": expected_pkg,
        "exit_code": exit_code,
        "status": status_label,
        "top_pass": top_pass,
        "top_fail": sum(len(t) for _, t in failures),
        "top_skip": reported_top_skip,
        "subtest_pass": sub_pass,
        "subtest_fail": sub_fail,
        "subtest_skip": reported_sub_skip,
        "subtest_skip_observable": observable,
        "failures": failures,
    }


def write_audit_json(path, payload):
    dest = Path(path)
    # Do not expose a partially written final inventory to the parent.
    tmp = tempfile.NamedTemporaryFile(mode="w", dir=dest.parent, encoding="utf-8", delete=False)
    try:
        with tmp:
            json.dump(payload, tmp, indent=2, ensure_ascii=False)
            tmp.write("\n")
        os.replace(tmp.name, dest)
    finally:
        Path(tmp.name).unlink(missing_ok=True)


def report_interruption(status, cleanup, *, enumerating=False):
    phase = "在包枚举阶段" if enumerating else ""
    if cleanup["zero_residual_verified"]:
        outcome = "已回收子进程并核验临时库零残留"
    else:
        outcome = "临时库清理未通过核验，请检查最终审计和清理错误"
    print(f"\nGo 测试{phase}收到终止信号（退出码 {status}），{outcome}", file=sys.stderr)


def run_isolated(opts, go_args):
    stop_event = threading.Event()
    sig_state = {"signum": None}
    previous_handlers = {}

    def handle_signal(signum, _frame):
        if sig_state["signum"] is None:
            sig_state["signum"] = signum
            stop_event.set()

    for sig in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
        previous_handlers[sig] = signal.getsignal(sig)
        signal.signal(sig, handle_signal)

    try:
        return run_owned_packages(opts, go_args, stop_event, sig_state)
    except OSError as exc:
        print(f"包隔离执行或写入最终审计失败 ({type(exc).__name__})", file=sys.stderr)
        return 128 + sig_state["signum"] if sig_state["signum"] is not None else 1
    finally:
        for sig, prev in previous_handlers.items():
            signal.signal(sig, prev)


def run_owned_packages(opts, go_args, stop_event, sig_state):
    required = ("workers", "container_id", "run_id", "owner", "pg_addr")
    missing = [k for k in required if not opts.get(k)]
    if missing:
        raise IsolationError(f"隔离模式缺少必需参数: {', '.join(missing)}")
    try:
        workers = int(opts["workers"])
    except ValueError as exc:
        raise IsolationError(f"隔离并发数必须为整数: {opts['workers']!r}") from exc

    validate_run_config(
        workers,
        opts["container_id"],
        opts["run_id"],
        opts["owner"],
        opts["pg_addr"],
        os.environ,
    )
    go_flags, list_flags, patterns = split_go_test_args(go_args)
    patterns, parts = split_part_patterns(patterns)
    if parts and any(f in ("-run", "-skip") or f.startswith(("-run=", "-skip=")) for f in go_flags):
        raise IsolationError("分份运行的包已经按测试名选好了用例，不能再加 -run 或 -skip")
    verbose_enabled, json_enabled = has_verbose_or_json_flag(go_flags)
    pkg_hard_timeout = None
    if opts.get("pkg_hard_timeout"):
        try:
            pkg_hard_timeout = float(opts["pkg_hard_timeout"])
        except ValueError as exc:
            raise IsolationError(f"单包硬超时参数非法: {opts['pkg_hard_timeout']!r}") from exc
        if pkg_hard_timeout <= 0:
            raise IsolationError("单包硬超时必须大于 0 秒")
    else:
        go_timeout_s = extract_go_timeout_seconds(go_flags)
        if go_timeout_s is not None:
            # Allow Go's native -timeout panic stacktrace first, then reap stuck process groups.
            pkg_hard_timeout = go_timeout_s + 60.0

    manager = DisposablePGManager(
        container_id=opts["container_id"],
        run_id=opts["run_id"],
        owner=opts["owner"],
        pg_addr=opts["pg_addr"],
    )
    manager.verify_container_ownership(os.environ)

    run_start = time.monotonic()
    try:
        enumerated = [] if stop_event.is_set() else enumerate_packages(
            list_flags, patterns, manager=manager, stop_event=stop_event
        )
        # A split package stands for its parts, in the order given.
        enumerated = [unit for pkg in enumerated for unit in parts.get(pkg, [pkg])]
        unit_flags = part_filters(parts, list_flags) if enumerated and sig_state["signum"] is None else {}
        if sig_state["signum"] is not None:
            manager.begin_shutdown_and_reap(grace_seconds=2.5)
            cleanup_info = manager.cleanup_and_verify_zero_residual()
            status = 128 + sig_state["signum"]
            if opts.get("audit_json"):
                write_audit_json(opts["audit_json"], {
                    "workers": workers,
                    "run_id": opts["run_id"],
                    "owner": opts["owner"],
                    "wall_s": round(time.monotonic() - run_start, 3),
                    "exit_code": status,
                    "signal_received": sig_state["signum"],
                    "enumerated_packages": enumerated,
                    "ordered_packages": [],
                    "completed_packages": [],
                    "missing_packages": [],
                    "packages": [],
                    "totals": {
                        "enumerated": len(enumerated),
                        "completed": 0,
                        "top_pass": 0,
                        "top_fail": 0,
                        "top_skip": None,
                        "subtest_pass": 0,
                        "subtest_fail": 0,
                        "subtest_skip": None,
                        "subtest_skip_observable": bool(verbose_enabled or json_enabled),
                    },
                    "cleanup": cleanup_info,
                    "worker_errors": [],
                })
            for err in cleanup_info["cleanup_errors"]:
                print(f"临时库清理核验失败：{err}", file=sys.stderr)
            report_interruption(status, cleanup_info, enumerating=True)
            return status
        ordered = order_packages_heavy_first(enumerated)
    except BaseException:
        manager.begin_shutdown_and_reap(grace_seconds=2.0)
        raise

    work_q = queue.Queue()
    for seq, pkg in enumerate(ordered, start=1):
        work_q.put((seq, pkg))

    output_lock = threading.Lock()
    results_lock = threading.Lock()
    package_results = []
    all_failures = []
    worker_errors = []
    base_env = dict(os.environ)

    with tempfile.TemporaryDirectory(prefix="hiops-ci-pkglogs-") as log_dir:
        os.chmod(log_dir, 0o700)

        def worker_loop():
            while not stop_event.is_set():
                try:
                    seq, pkg = work_q.get_nowait()
                except queue.Empty:
                    return
                db_name = manager.make_db_name(seq)
                log_path = Path(log_dir) / f"pkg-{seq:04d}.log"
                err_log_path = Path(log_dir) / f"pkg-{seq:04d}.stderr.log" if json_enabled else None
                db_created = False
                pkg_start = time.monotonic()
                rc = 0
                try:
                    db_created = manager.create_empty_db(db_name)
                    if not db_created or stop_event.is_set():
                        continue
                    pkg_env = manager.build_package_env(base_env, db_name)
                    cmd = ["go", "test", *go_flags, *unit_flags.get(pkg, []), pkg.split("@", 1)[0]]
                    with open(log_path, "wb") as log_f:
                        os.chmod(log_path, 0o600)
                        err_f = None
                        try:
                            if err_log_path is not None:
                                err_f = open(err_log_path, "wb")
                                os.chmod(err_log_path, 0o600)
                                proc = manager.spawn_process(
                                    cmd, pkg_env, log_f, pkg, stderr_file=err_f
                                )
                            else:
                                proc = manager.spawn_process(cmd, pkg_env, log_f, pkg)
                            if proc is None:
                                continue
                            timed_out = False
                            hard_deadline = (
                                time.monotonic() + pkg_hard_timeout
                                if pkg_hard_timeout is not None
                                else None
                            )
                            try:
                                while True:
                                    if proc.poll() is not None:
                                        raw_rc = proc.wait()
                                        manager.ensure_group_clean_after_exit(proc, grace_seconds=2.5)
                                        break
                                    if stop_event.is_set():
                                        manager.reap_process(proc, grace_seconds=2.5)
                                        raw_rc = proc.returncode if proc.returncode is not None else -signal.SIGTERM
                                        break
                                    if hard_deadline is not None and time.monotonic() >= hard_deadline:
                                        timed_out = True
                                        manager.reap_process(proc, grace_seconds=2.0)
                                        raw_rc = 124
                                        break
                                    time.sleep(0.05)
                            finally:
                                manager.ensure_group_clean_after_exit(proc, grace_seconds=2.0)
                        finally:
                            if err_f is not None:
                                err_f.close()
                    rc = 124 if timed_out else (raw_rc if raw_rc >= 0 else 128 - raw_rc)
                    parsed = parse_package_log(
                        log_path,
                        pkg,
                        rc,
                        verbose_enabled=verbose_enabled,
                        json_enabled=json_enabled,
                        stderr_path=err_log_path,
                    )
                    if timed_out:
                        parsed["status"] = "timeout"
                    parsed["db_name"] = db_name
                    parsed["duration_s"] = round(time.monotonic() - pkg_start, 3)

                    with output_lock:
                        with open(log_path, "rb") as rf:
                            for raw_line in rf:
                                sys.stdout.buffer.write(
                                    redact_output_line_bytes(raw_line, json_enabled=json_enabled)
                                )
                        sys.stdout.buffer.flush()
                        if err_log_path is not None and err_log_path.exists():
                            with open(err_log_path, "rb") as ef:
                                for raw_err_line in ef:
                                    sys.stderr.buffer.write(redact_secrets_bytes(raw_err_line))
                            sys.stderr.buffer.flush()

                    with results_lock:
                        package_results.append(parsed)
                        if parsed["failures"]:
                            all_failures.extend(parsed["failures"])
                except Exception as exc:  # noqa: BLE001 - record and propagate failure safely
                    with results_lock:
                        worker_errors.append(f"{pkg}: {redact_secrets(str(exc))}")
                        all_failures.append((pkg[:200], []))
                finally:
                    if db_created and not stop_event.is_set():
                        manager.drop_registered_db(db_name)
                    try:
                        log_path.unlink(missing_ok=True)
                    except OSError:
                        pass
                    if err_log_path is not None:
                        try:
                            err_log_path.unlink(missing_ok=True)
                        except OSError:
                            pass
                    work_q.task_done()

        threads = [
            threading.Thread(target=worker_loop, name=f"ci-pkg-worker-{idx}")
            for idx in range(workers)
        ]
        try:
            for t in threads:
                t.start()
            while not stop_event.is_set() and any(t.is_alive() for t in threads):
                time.sleep(0.05)
        except BaseException:
            stop_event.set()
            raise
        finally:
            manager.stop_accepting_work()
            # SQL commands have their own timeouts. Join every producer before
            # taking the final OID snapshot, even if CREATE finishes after TERM.
            for t in threads:
                if t.ident is not None:
                    t.join()
            manager.begin_shutdown_and_reap(grace_seconds=2.0)
            cleanup_info = manager.cleanup_and_verify_zero_residual()

    dropped = set(cleanup_info["confirmed_dropped_dbs"])
    for item in package_results:
        item["db_dropped"] = item["db_name"] in dropped
    completed_pkgs = [r["package"] for r in package_results]
    missing_pkgs = [p for p in enumerated if p not in set(completed_pkgs)]

    status = 0
    if sig_state["signum"] is not None:
        status = 128 + sig_state["signum"]
    else:
        for r in package_results:
            if r["exit_code"] != 0:
                status = r["exit_code"]
                break
        if status == 0 and (
            worker_errors
            or not cleanup_info["zero_residual_verified"]
            or missing_pkgs
        ):
            status = 1

    all_skip_observable = all(r["subtest_skip_observable"] for r in package_results) if package_results else bool(verbose_enabled or json_enabled)
    observed_top_skips = sum(r["top_skip"] for r in package_results if r["top_skip"] is not None)
    observed_sub_skips = sum(r["subtest_skip"] for r in package_results if r["subtest_skip"] is not None)
    total_top_skip = observed_top_skips if (all_skip_observable or observed_top_skips > 0) else None
    total_sub_skip = observed_sub_skips if (all_skip_observable or observed_sub_skips > 0) else None

    if opts.get("audit_json"):
        audit_payload = {
            "workers": workers,
            "run_id": opts["run_id"],
            "owner": opts["owner"],
            "wall_s": round(time.monotonic() - run_start, 3),
            "exit_code": status,
            "signal_received": sig_state["signum"],
            "enumerated_packages": enumerated,
            "ordered_packages": ordered,
            "completed_packages": completed_pkgs,
            "missing_packages": missing_pkgs,
            "packages": [
                {k: v for k, v in r.items() if k != "failures"}
                for r in sorted(package_results, key=lambda item: item["package"])
            ],
            "totals": {
                "enumerated": len(enumerated),
                "completed": len(completed_pkgs),
                "top_pass": sum(r["top_pass"] for r in package_results),
                "top_fail": sum(r["top_fail"] for r in package_results),
                "top_skip": total_top_skip,
                "subtest_pass": sum(r["subtest_pass"] for r in package_results),
                "subtest_fail": sum(r["subtest_fail"] for r in package_results),
                "subtest_skip": total_sub_skip,
                "subtest_skip_observable": all_skip_observable,
            },
            "cleanup": cleanup_info,
            "worker_errors": worker_errors,
        }
        write_audit_json(opts["audit_json"], audit_payload)

    for err in worker_errors:
        print(f"包隔离执行错误：{err}", file=sys.stderr)
    for err in cleanup_info["cleanup_errors"]:
        print(f"临时库清理核验失败：{err}", file=sys.stderr)
    if sig_state["signum"] is None and missing_pkgs:
        print(f"存在未完成测试包（共 {len(missing_pkgs)} 个）", file=sys.stderr)

    if status != 0:
        if sig_state["signum"] is not None:
            report_interruption(status, cleanup_info)
        if all_failures:
            report(all_failures, status)
        elif sig_state["signum"] is None:
            report([], status)
    return status


def main():
    try:
        isolated_opts, go_args = parse_cli_args(sys.argv[1:])
        if isolated_opts:
            return run_isolated(isolated_opts, go_args)
    except IsolationError as exc:
        print(f"CI 临时库隔离校验失败：{redact_secrets(str(exc))}", file=sys.stderr)
        return 2

    with subprocess.Popen(
        ["go", "test", *go_args], stdout=subprocess.PIPE, stderr=subprocess.STDOUT
    ) as proc:
        failures = stream(proc.stdout, sys.stdout.buffer)
        status = proc.wait()
    if status:
        report(failures, status)
    return status if status >= 0 else 128 - status


if __name__ == "__main__":
    sys.exit(main())
