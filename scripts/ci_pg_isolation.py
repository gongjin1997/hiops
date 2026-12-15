"""Isolated per-package empty-DB lifecycle and ownership guard for scripts/ci.

Strictly scoped to the single disposable PG16 container created by the current
scripts/ci invocation:
- Verifies Docker container labels (hiops.ci.owned=true, hiops.ci.run_id, role=pg)
  and loopback published port before issuing any SQL.
- Rejects any external DSN target, URL query location/identity overrides
  (dbname/database/host/hostaddr/port/user/password/passfile/service/options),
  duplicate DSN keys, invalid worker count (> 2), or template DB env.
- Creates an empty owner-scoped database per package (never TEMPLATE cloning).
- Distinguishes attempted_dbs from actually created_dbs (name -> oid): only
  databases confirmed created by this run are registered with their actual OID.
  Pre-existing or unregistered same-prefix databases are never dropped and are
  never miscounted as residuals of this run.
- Tracks active subprocess groups in the parent process; on signal/timeout/error,
  reaps all subprocess groups first, drops only registered (datname, oid, owner)
  matches, and verifies zero residual created OIDs.
"""
import json
import os
import re
import secrets
import shlex
import signal
import subprocess
import threading
import time
from urllib.parse import parse_qsl, urlencode, urlsplit, urlunsplit

MAX_ISOLATED_WORKERS = 2
DSN_ENV_VARS = (
    "HIOPS_TEST_DATABASE_URL",
    "HIOPS_TEST_CATALOG_DSN",
    "HIOPS_TEST_RELEASE_DSN",
)
FORBIDDEN_TEMPLATE_ENVS = (
    "HIOPS_TEST_TEMPLATE_DB",
    "CI_TEST_TEMPLATE_DB",
)
FORBIDDEN_URL_QUERY_KEYS = frozenset({
    "dbname",
    "database",
    "host",
    "hostaddr",
    "port",
    "user",
    "password",
    "passfile",
    "service",
    "pgservice",
    "target_session_attrs",
    "options",
})
FORBIDDEN_KV_KEYS = frozenset({
    "database",
    "service",
    "pgservice",
    "passfile",
    "target_session_attrs",
    "options",
})

RUN_ID_RE = re.compile(r"^[0-9a-f]{8,32}$")
OWNER_RE = re.compile(r"^[a-z][a-z0-9_]{0,31}$")
CONTAINER_ID_RE = re.compile(r"^[0-9a-f]{12,64}$")
LOOPBACK_ADDR_RE = re.compile(r"^127\.0\.0\.1:([1-9][0-9]{0,4})$")
DB_NAME_RE = re.compile(r"^hiops_ci_[0-9a-f]{8,32}_p[0-9]{4}$")
URL_CRED_RE = re.compile(r"(postgres(?:ql)?://[^/\s:@]+:)([^/\s@]+)(@)")
KV_PASS_RE = re.compile(
    r"(\bpassword\s*=\s*)(?:'(?:\\.|[^'])*'|\"(?:\\.|[^\"])*\"|[^\s]+)",
    re.IGNORECASE,
)
URL_CRED_BYTES_RE = re.compile(rb"(postgres(?:ql)?://[^/\s:@]+:)([^/\s@]+)(@)")
KV_PASS_BYTES_RE = re.compile(
    rb"(\bpassword\s*=\s*)(?:'(?:\\.|[^'])*'|\"(?:\\.|[^\"])*\"|[^\s]+)",
    re.IGNORECASE,
)


class IsolationError(RuntimeError):
    """Raised when ownership, DSN, worker-cap, or cleanup invariants fail."""


def redact_secrets(text):
    """Strip any embedded PostgreSQL credentials from diagnostic text."""
    text = URL_CRED_RE.sub(r"\1***\3", text)
    text = KV_PASS_RE.sub(r"\1***", text)
    return text


def redact_json_value(value):
    """Recursively redact secrets inside decoded JSON strings without altering structure."""
    if isinstance(value, str):
        return redact_secrets(value)
    if isinstance(value, list):
        return [redact_json_value(item) for item in value]
    if isinstance(value, dict):
        return {
            (redact_secrets(k) if isinstance(k, str) else k): redact_json_value(v)
            for k, v in value.items()
        }
    return value


def _redact_plain_bytes(data):
    data = URL_CRED_BYTES_RE.sub(rb"\1***\3", data)
    data = KV_PASS_BYTES_RE.sub(rb"\1***", data)
    return data


def _try_redact_json_line_bytes(raw_line):
    """If raw_line is a valid JSON object line, redact its string fields and re-encode valid JSON."""
    stripped = raw_line.strip()
    if not (stripped.startswith(b"{") and stripped.endswith(b"}")):
        return None
    try:
        parsed = json.loads(stripped.decode("utf-8", errors="replace"))
    except json.JSONDecodeError:
        return None
    if not isinstance(parsed, dict):
        return None
    redacted = redact_json_value(parsed)
    ending = b"\r\n" if raw_line.endswith(b"\r\n") else (b"\n" if raw_line.endswith(b"\n") else b"")
    encoded = json.dumps(redacted, ensure_ascii=False, separators=(",", ":")).encode("utf-8")
    return encoded + ending


def redact_secrets_bytes(data):
    """Strip any embedded PostgreSQL credentials from raw log line bytes while preserving JSON lines."""
    json_redacted = _try_redact_json_line_bytes(data)
    if json_redacted is not None:
        return json_redacted
    return _redact_plain_bytes(data)


def redact_output_line_bytes(raw_line, json_enabled=False):
    """Redact one output line; under -json decode, redact JSON fields, and re-serialize valid JSON."""
    if json_enabled:
        stripped = raw_line.strip()
        if not stripped:
            return raw_line
        try:
            parsed = json.loads(stripped.decode("utf-8", errors="replace"))
        except json.JSONDecodeError:
            return _redact_plain_bytes(raw_line)
        redacted = redact_json_value(parsed)
        ending = b"\r\n" if raw_line.endswith(b"\r\n") else (b"\n" if raw_line.endswith(b"\n") else b"")
        encoded = json.dumps(redacted, ensure_ascii=False, separators=(",", ":")).encode("utf-8")
        return encoded + ending
    return redact_secrets_bytes(raw_line)


def parse_pg_bool_strict(raw):
    """Parse PostgreSQL boolean text strictly; reject empty or unknown values fail-closed.

    PostgreSQL `bool::text` emits 'true'/'false', while raw `psql -At` emits 't'/'f'.
    Any other value returns (None, reason) so callers refuse destructive cleanup.
    """
    if not isinstance(raw, str):
        return None, f"非法布尔类型: {raw!r}"
    token = raw.strip()
    if token in ("true", "t"):
        return True, None
    if token in ("false", "f"):
        return False, None
    return None, f"未知布尔值: {raw!r}"


def pgid_has_live_members(pgid):
    """Return True if any process still exists in POSIX process group pgid."""
    try:
        os.killpg(pgid, 0)
        return True
    except ProcessLookupError:
        return False
    except PermissionError:
        return True


def validate_run_config(workers, container_id, run_id, owner, pg_addr, env=None):
    """Validate isolated-PG invocation parameters and reject forbidden states."""
    if not isinstance(workers, int) or workers < 1 or workers > MAX_ISOLATED_WORKERS:
        raise IsolationError(
            f"隔离并发数必须在 1 至 {MAX_ISOLATED_WORKERS} 之间，收到 {workers!r}"
        )
    if not CONTAINER_ID_RE.match(container_id or ""):
        raise IsolationError("PG 容器 ID 非法，仅允许当前 CI 创建的实际容器 ID")
    if not RUN_ID_RE.match(run_id or ""):
        raise IsolationError("运行标识 run_id 非法，需为 8 至 32 位小写十六进制")
    if not OWNER_RE.match(owner or ""):
        raise IsolationError("数据库所有者标识非法")
    m = LOOPBACK_ADDR_RE.match(pg_addr or "")
    if not m:
        raise IsolationError("PG 地址必须为本机回环 127.0.0.1:<port>")
    port = int(m.group(1))
    if port < 1 or port > 65535:
        raise IsolationError("PG 端口超出合法范围")
    check_env = os.environ if env is None else env
    for key in FORBIDDEN_TEMPLATE_ENVS:
        if (check_env.get(key) or "").strip():
            raise IsolationError(f"当前阶段禁止模板库克隆，请勿设置 {key}")
    return ("127.0.0.1", port)


def _parse_kv_dsn(raw):
    """Parse PostgreSQL libpq keyword=value DSN into ordered (key, value) pairs."""
    pairs = []
    i = 0
    n = len(raw)
    while i < n:
        while i < n and raw[i].isspace():
            i += 1
        if i >= n:
            break
        k_start = i
        while i < n and not raw[i].isspace() and raw[i] != "=":
            i += 1
        key = raw[k_start:i]
        if not key or not re.match(r"^[A-Za-z_][A-Za-z0-9_]*$", key):
            raise IsolationError("关键字 DSN 存在非法参数名")
        while i < n and raw[i].isspace():
            i += 1
        if i >= n or raw[i] != "=":
            raise IsolationError("关键字 DSN 缺少赋值号")
        i += 1
        while i < n and raw[i].isspace():
            i += 1
        if i >= n:
            raise IsolationError("关键字 DSN 存在空值")
        if raw[i] == "'":
            i += 1
            buf = []
            closed = False
            while i < n:
                ch = raw[i]
                if ch == "\\":
                    i += 1
                    if i >= n:
                        raise IsolationError("关键字 DSN 转义未闭合")
                    buf.append(raw[i])
                    i += 1
                elif ch == "'":
                    closed = True
                    i += 1
                    break
                else:
                    buf.append(ch)
                    i += 1
            if not closed:
                raise IsolationError("关键字 DSN 单引号未闭合")
            val = "".join(buf)
        else:
            v_start = i
            while i < n and not raw[i].isspace():
                if raw[i] == "\\" and i + 1 < n:
                    i += 2
                else:
                    i += 1
            val = raw[v_start:i]
        pairs.append((key, val))
    if not pairs:
        raise IsolationError("关键字 DSN 为空")
    return pairs


def _format_kv_value(val):
    if val != "" and re.match(r"^[A-Za-z0-9_./:@+-]+$", val):
        return val
    escaped = val.replace("\\", "\\\\").replace("'", "\\'")
    return f"'{escaped}'"


def rewrite_dsn_database(raw_dsn, expected_host, expected_port, expected_user, new_dbname):
    """Validate raw_dsn points strictly to (expected_host, expected_port, expected_user)
    without duplicate/overriding routing parameters, and rewrite only its database name
    to new_dbname. Supports URL and keyword=value DSNs.
    """
    if not raw_dsn or any(c in raw_dsn for c in ("\x00", "\r", "\n")):
        raise IsolationError("DSN 为空或包含非法控制字符")
    if not DB_NAME_RE.match(new_dbname or ""):
        raise IsolationError(f"目标临时库名不符合本次隔离规范: {new_dbname!r}")

    if raw_dsn.startswith("postgres://") or raw_dsn.startswith("postgresql://"):
        parts = urlsplit(raw_dsn)
        if parts.scheme not in ("postgres", "postgresql"):
            raise IsolationError("DSN 协议非法")
        if parts.fragment:
            raise IsolationError("URL DSN 不允许包含片段标识")
        hostport = parts.netloc.rsplit("@", 1)[-1]
        if "," in hostport:
            raise IsolationError("URL DSN 不允许多主机地址列表")
        if parts.hostname != expected_host:
            raise IsolationError(
                f"拒绝操作外部库：DSN 主机 {parts.hostname!r} 与当前 CI 容器 {expected_host!r} 不符"
            )
        if parts.port != expected_port:
            raise IsolationError(
                f"拒绝操作外部库：DSN 端口 {parts.port!r} 与当前 CI 容器 {expected_port} 不符"
            )
        if parts.username != expected_user:
            raise IsolationError(
                f"拒绝操作非所属角色：DSN 用户 {parts.username!r} 与当前 CI 所有者 {expected_user!r} 不符"
            )
        path_db = parts.path.lstrip("/")
        if "/" in path_db:
            raise IsolationError("URL DSN 数据库路径格式非法")
        seen_qkeys = set()
        query = []
        for k, v in parse_qsl(parts.query, keep_blank_values=True):
            kl = k.lower()
            if kl in FORBIDDEN_URL_QUERY_KEYS:
                raise IsolationError(
                    f"拒绝重复或覆盖连接定位参数：URL DSN 查询串禁止包含 {k}"
                )
            if kl in seen_qkeys:
                raise IsolationError(f"URL DSN 查询串包含重复键 {k}")
            seen_qkeys.add(kl)
            if kl != "search_path":
                query.append((k, v))
        return urlunsplit((parts.scheme, parts.netloc, "/" + new_dbname, urlencode(query), ""))

    if "://" in raw_dsn:
        raise IsolationError("不支持非 PostgreSQL 协议的 DSN")

    pairs = _parse_kv_dsn(raw_dsn)
    seen = {}
    for k, v in pairs:
        kl = k.lower()
        if kl in FORBIDDEN_KV_KEYS:
            raise IsolationError(f"拒绝关键字 DSN 覆盖或外部定位参数 {k}")
        if kl in seen:
            raise IsolationError(f"关键字 DSN 包含重复键 {k}")
        seen[kl] = v
    host = seen.get("host", "")
    hostaddr = seen.get("hostaddr", "")
    port_str = seen.get("port", "")
    user = seen.get("user", "")
    if "," in host or "," in hostaddr or "," in port_str:
        raise IsolationError("关键字 DSN 不允许多主机或多端口列表")
    if host != expected_host or (hostaddr and hostaddr != expected_host):
        raise IsolationError(
            f"拒绝操作外部库：关键字 DSN 主机与当前 CI 容器 {expected_host!r} 不符"
        )
    if port_str != str(expected_port):
        raise IsolationError(
            f"拒绝操作外部库：关键字 DSN 端口 {port_str!r} 与当前 CI 容器 {expected_port} 不符"
        )
    if user != expected_user:
        raise IsolationError(
            f"拒绝操作非所属角色：关键字 DSN 用户 {user!r} 与当前 CI 所有者 {expected_user!r} 不符"
        )
    rewritten = []
    replaced = False
    for k, v in pairs:
        if k.lower() == "dbname":
            rewritten.append(("dbname", new_dbname))
            replaced = True
        else:
            rewritten.append((k, v))
    if not replaced:
        rewritten.append(("dbname", new_dbname))
    return " ".join(f"{k}={_format_kv_value(v)}" for k, v in rewritten)


class DisposablePGManager:
    """Owns per-package empty DBs (keyed by exact name+oid+owner) and active Go test process groups."""

    def __init__(self, container_id, run_id, owner, pg_addr, docker_bin="docker"):
        self.expected_host, self.expected_port = validate_run_config(
            1, container_id, run_id, owner, pg_addr
        )
        self.container_id = container_id
        self.run_id = run_id
        self.owner = owner
        self.pg_addr = pg_addr
        self.docker_bin = docker_bin
        self.db_prefix = f"hiops_ci_{run_id}_"
        # One unguessable marker per manager, below PostgreSQL's 63-byte limit.
        # It identifies only our CREATE sessions, never ownership of a database.
        self._create_app = f"ci_create_{run_id}_{secrets.token_hex(8)}"

        self._lock = threading.Lock()
        self._stopping = False
        self._attempted_dbs = set()
        self._created_dbs = {}  # db_name -> actual PG oid created by THIS run
        self._dropped_dbs = set()
        self._anomalous_dbs = set()
        self._active_procs = {}
        self._active_pgids = set()
        self._cleanup_errors = []

    def verify_container_ownership(self, base_env):
        """Confirm container_id is running, labeled for this run_id, and all 3 DSNs are clean."""
        fmt = (
            '{{.Id}}|{{.State.Running}}|'
            '{{index .Config.Labels "hiops.ci.owned"}}|'
            '{{index .Config.Labels "hiops.ci.run_id"}}|'
            '{{index .Config.Labels "hiops.ci.role"}}'
        )
        res = subprocess.run(
            [self.docker_bin, "inspect", "--format", fmt, self.container_id],
            capture_output=True,
            text=True,
            check=False,
            timeout=15,
        )
        if res.returncode != 0:
            raise IsolationError(
                f"无法核验 PG 容器归属（退出码 {res.returncode}）: {redact_secrets(res.stderr.strip())}"
            )
        fields = res.stdout.strip().split("|")
        if len(fields) != 5:
            raise IsolationError("PG 容器 inspect 输出格式异常")
        actual_id, running, owned, label_run, role = fields
        if not actual_id.startswith(self.container_id) and actual_id != self.container_id:
            raise IsolationError("PG 容器实际 ID 与登记值不符")
        if running != "true":
            raise IsolationError("登记的 PG 容器未处于运行状态")
        if owned != "true" or label_run != self.run_id or role != "pg":
            raise IsolationError(
                "拒绝操作非本次 CI 自建 PG 容器（容器所有权标签与当前 run_id 不匹配）"
            )

        port_res = subprocess.run(
            [self.docker_bin, "port", self.container_id, "5432/tcp"],
            capture_output=True,
            text=True,
            check=False,
            timeout=15,
        )
        if port_res.returncode != 0:
            raise IsolationError("无法核验 PG 容器端口映射")
        published = [line.strip() for line in port_res.stdout.splitlines() if line.strip()]
        if self.pg_addr not in published:
            raise IsolationError(
                f"拒绝操作外部库：登记地址 {self.pg_addr} 不在容器端口映射 {published} 中"
            )

        probe_db = self.make_db_name(0)
        for key in DSN_ENV_VARS:
            raw = (base_env.get(key) or "").strip()
            if not raw:
                raise IsolationError(f"缺少必需的测试库环境变量 {key}")
            rewrite_dsn_database(
                raw, self.expected_host, self.expected_port, self.owner, probe_db
            )

    def make_db_name(self, seq):
        name = f"{self.db_prefix}p{seq:04d}"
        if not DB_NAME_RE.match(name) or len(name) > 63:
            raise IsolationError(f"生成的临时库名非法: {name!r}")
        return name

    def build_package_env(self, base_env, db_name):
        env = dict(base_env)
        for key in DSN_ENV_VARS:
            env[key] = rewrite_dsn_database(
                base_env[key],
                self.expected_host,
                self.expected_port,
                self.owner,
                db_name,
            )
        return env

    def _psql_commands(self, sql_commands, timeout=30):
        # Killing the docker client alone does not cancel a blocked server command.
        # Leave room for connecting and for each separate -c in the client budget.
        sql_budget = max(timeout - 10, timeout / 2)  # Short polls also need a usable server budget.
        statement_ms = max(1, int(1000 * sql_budget / len(sql_commands)))
        cmd = [
            self.docker_bin,
            "exec",
            "-e", "PGCONNECT_TIMEOUT=5",
            "-e", f"PGOPTIONS=-c statement_timeout={statement_ms}",
        ]
        if sql_commands[0].startswith("CREATE DATABASE "):
            cmd.extend(["-e", f"PGAPPNAME={self._create_app}"])
        cmd.extend([
            self.container_id,
            "psql",
            "-X",
            "-U",
            self.owner,
            "-d",
            "postgres",
            "-v",
            "ON_ERROR_STOP=1",
            "-Atq",
        ])
        for sql in sql_commands:
            cmd.extend(["-c", sql])
        try:
            return subprocess.run(
                # A group signal should reach the supervisor, not detach docker
                # from a still-running CREATE before its OID can be collected.
                cmd, capture_output=True, text=True, check=False, timeout=timeout,
                start_new_session=True,
            )
        except (OSError, subprocess.SubprocessError, UnicodeError) as exc:
            # Keep transport failures on the same audited path as psql errors.
            return subprocess.CompletedProcess([], 1, "", f"无法确认数据库命令结果 ({type(exc).__name__})")

    def _psql(self, sql, timeout=30):
        return self._psql_commands([sql], timeout=timeout)

    def create_empty_db(self, db_name):
        """Create an empty owner-scoped DB and register (db_name -> actual oid) ONLY on success.

        Pre-existing same-name databases cause CREATE DATABASE to fail and are NEVER
        added to _created_dbs, ensuring cleanup will never drop an existing DB.
        """
        if not DB_NAME_RE.match(db_name) or not db_name.startswith(self.db_prefix):
            raise IsolationError(f"拒绝创建未绑定本次 run_id 的库: {db_name!r}")
        with self._lock:
            if self._stopping:
                return False
            self._attempted_dbs.add(db_name)

        create_sql = f'CREATE DATABASE "{db_name}" OWNER "{self.owner}";'
        oid_sql = (
            "SELECT oid FROM pg_database "
            f"WHERE datname = '{db_name}' AND NOT datistemplate "
            f"AND pg_catalog.pg_get_userbyid(datdba) = '{self.owner}';"
        )
        res = self._psql_commands([create_sql, oid_sql], timeout=60)
        if res.returncode != 0:
            raise IsolationError(
                f"创建包独占空白库 {db_name} 失败: {redact_secrets(res.stderr.strip())}"
            )
        oid_lines = [line.strip() for line in res.stdout.splitlines() if line.strip()]
        if len(oid_lines) != 1 or not oid_lines[0].isdigit() or int(oid_lines[0]) <= 0:
            raise IsolationError(
                f"创建包独占空白库 {db_name} 后未能读取合法 OID: {res.stdout.strip()!r}"
            )
        created_oid = int(oid_lines[0])
        with self._lock:
            # A successful CREATE still belongs to this run after a stop request.
            # The launcher's stop event prevents dispatching the next Go process.
            self._created_dbs[db_name] = created_oid
        return True

    def _query_db_identity_rows(self, sql, timeout=30):
        """Run a SELECT datname||'|'||oid||'|'||owner||'|'||datistemplate::text query."""
        res = self._psql(sql, timeout=timeout)
        if res.returncode != 0:
            return None, redact_secrets(res.stderr.strip())
        rows = []
        for line in res.stdout.splitlines():
            raw = line.strip()
            if not raw:
                continue
            parts = raw.split("|")
            if len(parts) != 4 or not parts[0] or not parts[1].isdigit() or int(parts[1]) <= 0 or not parts[2]:
                return None, f"pg_database 返回格式异常: {raw!r}"
            is_template, bool_err = parse_pg_bool_strict(parts[3])
            if bool_err is not None:
                return None, f"pg_database 返回模板标记异常（{bool_err}）: {raw!r}"
            rows.append({
                "name": parts[0],
                "oid": int(parts[1]),
                "owner": parts[2],
                "is_template": is_template,
            })
        return rows, None

    def drop_registered_db(self, db_name):
        """Drop db_name ONLY if confirmed created by this run AND exact (datname, oid, owner, !template) matches.

        If the created OID changed owner/name/template flag, OR if a different OID now holds
        db_name, preserve the database untouched and record an explicit cleanup error.
        """
        with self._lock:
            expected_oid = self._created_dbs.get(db_name)
            if expected_oid is None:
                raise IsolationError(f"拒绝删除未在本进程成功建库登记的库: {db_name!r}")
            if db_name in self._dropped_dbs:
                return True
        inspect_sql = (
            "SELECT datname || '|' || oid::text || '|' || pg_catalog.pg_get_userbyid(datdba) || '|' || datistemplate::text "
            "FROM pg_database "
            f"WHERE datname = '{db_name}' OR oid = {expected_oid} "
            "ORDER BY oid;"
        )
        rows, err_msg = self._query_db_identity_rows(inspect_sql, timeout=30)
        if err_msg is not None:
            err = f"核验临时库 {db_name} (oid={expected_oid}) 归属失败: {err_msg}"
            with self._lock:
                self._cleanup_errors.append(err)
            return False
        if not rows:
            with self._lock:
                self._dropped_dbs.add(db_name)
            return True

        by_oid = [r for r in rows if r["oid"] == expected_oid]
        by_name_other_oid = [r for r in rows if r["name"] == db_name and r["oid"] != expected_oid]

        if by_oid:
            rec = by_oid[0]
            if rec["name"] != db_name or rec["owner"] != self.owner or rec["is_template"] is not False:
                err = (
                    f"临时库 {db_name} (oid={expected_oid}) 归属异常"
                    f"（实际名={rec['name']}、属主={rec['owner']}、template={rec['is_template']}），保留对象并报错"
                )
                with self._lock:
                    self._anomalous_dbs.add(db_name)
                    self._cleanup_errors.append(err)
                return False
            drop_sql = f'DROP DATABASE IF EXISTS "{db_name}" WITH (FORCE);'
            res = self._psql(drop_sql, timeout=60)
            if res.returncode != 0:
                err = f"清理临时库 {db_name} (oid={expected_oid}) 失败: {redact_secrets(res.stderr.strip())}"
                with self._lock:
                    self._cleanup_errors.append(err)
                return False
            with self._lock:
                self._dropped_dbs.add(db_name)
            return True

        if by_name_other_oid:
            other = by_name_other_oid[0]
            err = (
                f"临时库 {db_name} 原 OID={expected_oid} 已被同名异 OID={other['oid']}"
                f"（属主={other['owner']}）替代，保留替代对象并报错"
            )
            with self._lock:
                self._anomalous_dbs.add(db_name)
                self._cleanup_errors.append(err)
            return False

        with self._lock:
            self._dropped_dbs.add(db_name)
        return True

    def spawn_process(self, cmd, env, stdout_file, pkg, stderr_file=subprocess.STDOUT):
        """Atomically check shutdown state, launch child in its own process group, and register it."""
        with self._lock:
            if self._stopping:
                return None
            proc = subprocess.Popen(
                cmd,
                env=env,
                stdout=stdout_file,
                stderr=stderr_file,
                start_new_session=True,
            )
            self._active_procs[proc.pid] = (proc, pkg)
            self._active_pgids.add(proc.pid)
            return proc

    def unregister_process(self, proc):
        with self._lock:
            self._active_procs.pop(proc.pid, None)
            if not pgid_has_live_members(proc.pid):
                self._active_pgids.discard(proc.pid)

    def reap_process(self, proc, grace_seconds=2.5):
        """Terminate and reap the ENTIRE registered process group (including descendants surviving leader exit)."""
        pgid = proc.pid
        try:
            os.killpg(pgid, signal.SIGTERM)
        except ProcessLookupError:
            pass
        except PermissionError:
            if proc.poll() is None:
                try:
                    proc.terminate()
                except ProcessLookupError:
                    pass

        deadline = time.monotonic() + grace_seconds
        leader_reaped = False
        while True:
            if not leader_reaped and proc.poll() is not None:
                try:
                    proc.wait(timeout=0.5)
                except subprocess.TimeoutExpired:
                    pass
                else:
                    leader_reaped = True
            if leader_reaped and not pgid_has_live_members(pgid):
                break
            if time.monotonic() >= deadline:
                break
            time.sleep(0.05)

        if not leader_reaped or pgid_has_live_members(pgid):
            try:
                os.killpg(pgid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            except PermissionError:
                if proc.poll() is None:
                    try:
                        proc.kill()
                    except ProcessLookupError:
                        pass
            kill_deadline = time.monotonic() + 3.0
            while True:
                if not leader_reaped:
                    try:
                        proc.wait(timeout=0.1)
                        leader_reaped = True
                    except subprocess.TimeoutExpired:
                        pass
                if leader_reaped and not pgid_has_live_members(pgid):
                    break
                if time.monotonic() >= kill_deadline:
                    break
                time.sleep(0.05)

        if not leader_reaped:
            try:
                proc.wait(timeout=1.0)
                leader_reaped = True
            except subprocess.TimeoutExpired:
                with self._lock:
                    self._cleanup_errors.append(f"子进程组首进程 {pgid} 回收超时")
        if pgid_has_live_members(pgid):
            with self._lock:
                self._cleanup_errors.append(f"子进程组 {pgid} 仍有存活成员未回收")
        self.unregister_process(proc)

    def ensure_group_clean_after_exit(self, proc, grace_seconds=2.0):
        """After leader exit & wait(), verify no same-group descendant remains alive; reap if any."""
        pgid = proc.pid
        if proc.poll() is None:
            self.reap_process(proc, grace_seconds=grace_seconds)
            return
        if pgid_has_live_members(pgid):
            self.reap_process(proc, grace_seconds=grace_seconds)
        else:
            self.unregister_process(proc)

    def stop_accepting_work(self):
        """Close dispatch without racing a worker that is reaping its process group."""
        with self._lock:
            self._stopping = True

    def begin_shutdown_and_reap(self, grace_seconds=2.5):
        """Prevent new spawns/DB creations, terminate and reap all active child process groups."""
        with self._lock:
            self._stopping = True
            procs = [entry[0] for entry in self._active_procs.values()]
            extra_pgids = set(self._active_pgids) - {p.pid for p in procs}
        for pgid in extra_pgids:
            if pgid_has_live_members(pgid):
                try:
                    os.killpg(pgid, signal.SIGTERM)
                except (ProcessLookupError, PermissionError):
                    pass
        for proc in procs:
            try:
                os.killpg(proc.pid, signal.SIGTERM)
            except ProcessLookupError:
                pass
            except PermissionError:
                if proc.poll() is None:
                    try:
                        proc.terminate()
                    except ProcessLookupError:
                        pass

        deadline = time.monotonic() + grace_seconds
        reaped = set()
        while time.monotonic() < deadline:
            all_clear = True
            for proc in procs:
                pgid = proc.pid
                if pgid not in reaped and proc.poll() is not None:
                    try:
                        proc.wait(timeout=0.5)
                        reaped.add(pgid)
                    except subprocess.TimeoutExpired:
                        pass
                if pgid not in reaped or pgid_has_live_members(pgid):
                    all_clear = False
            if all_clear:
                break
            time.sleep(0.05)

        for proc in procs:
            pgid = proc.pid
            if pgid not in reaped or pgid_has_live_members(pgid):
                try:
                    os.killpg(pgid, signal.SIGKILL)
                except ProcessLookupError:
                    pass
                except PermissionError:
                    if proc.poll() is None:
                        try:
                            proc.kill()
                        except ProcessLookupError:
                            pass

        kill_deadline = time.monotonic() + 3.0
        for proc in procs:
            pgid = proc.pid
            while True:
                if pgid not in reaped:
                    try:
                        proc.wait(timeout=0.1)
                        reaped.add(pgid)
                    except subprocess.TimeoutExpired:
                        pass
                if pgid in reaped and not pgid_has_live_members(pgid):
                    break
                if time.monotonic() >= kill_deadline:
                    break
                time.sleep(0.05)
            if pgid not in reaped:
                with self._lock:
                    self._cleanup_errors.append(f"子进程组首进程 {pgid} 回收超时")
            if pgid_has_live_members(pgid):
                with self._lock:
                    self._cleanup_errors.append(f"子进程组 {pgid} 仍有存活成员未回收")
            self.unregister_process(proc)

        for pgid in extra_pgids:
            if pgid_has_live_members(pgid):
                try:
                    os.killpg(pgid, signal.SIGKILL)
                except (ProcessLookupError, PermissionError):
                    pass
                end_t = time.monotonic() + 2.0
                while pgid_has_live_members(pgid) and time.monotonic() < end_t:
                    time.sleep(0.05)
            if pgid_has_live_members(pgid):
                with self._lock:
                    self._cleanup_errors.append(f"子进程组 {pgid} 仍有存活成员未回收")
            else:
                with self._lock:
                    self._active_pgids.discard(pgid)

    def _wait_for_create_sessions(self, timeout=30.0):
        """Wait for detached psql sessions, without cancelling or claiming any DB.

        The docker exec client can disappear while the server is still waiting
        for a CREATE lock. Count entire tagged sessions, including idle intervals
        between statements. Allow for the 25s server statement timeout.
        """
        sql = (
            "SELECT count(*) FROM pg_catalog.pg_stat_activity "
            "WHERE pid <> pg_backend_pid() AND backend_type = 'client backend' "
            "AND datname = current_database() AND usename = current_user "
            f"AND application_name = '{self._create_app}';"
        )
        deadline = time.monotonic() + timeout
        empty = False
        reason = "未确认建库会话已结束"
        while True:
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                return reason
            result = self._psql(sql, timeout=min(12.0, remaining))
            count = result.stdout.strip()
            if result.returncode or not re.fullmatch(r"[0-9]+", count):
                reason = "无法查询本次建库会话"
                empty = False
            elif count == "0":
                # Two separate snapshots avoid accepting a transient empty poll.
                if empty:
                    return None
                empty = True
                reason = "未确认建库会话已结束"
            else:
                reason = f"仍有 {count} 个本次建库会话未结束"
                empty = False
            time.sleep(min(0.25, max(0, deadline - time.monotonic())))

    def cleanup_and_verify_zero_residual(self):
        """Drop every DB successfully created by this run and verify zero residual created OIDs.

        - Any created OID still present (including owner-changed or renamed) is reported in
          residual_dbs and cleanup_errors (causing non-zero exit) and is NOT dropped if ownership
          drifted.
        - Unregistered same-prefix DBs (never created by this run, different OID) are preserved
          untouched and reported separately under unregistered_prefix_dbs rather than residual_dbs.
        """
        with self._lock:
            created_snapshot = dict(self._created_dbs)
            pending = sorted(set(created_snapshot) - self._dropped_dbs - self._anomalous_dbs)
            all_attempted = sorted(self._attempted_dbs)
        unconfirmed = sorted(set(all_attempted) - set(created_snapshot))
        # All local producers have joined. A lost result still needs a server
        # barrier before the last inventory and the parent's container cleanup.
        session_error = self._wait_for_create_sessions() if unconfirmed else None
        for db_name in pending:
            self.drop_registered_db(db_name)

        created_oids = sorted(set(created_snapshot.values()))
        oid_clause = ""
        if created_oids:
            oid_list = ", ".join(str(x) for x in created_oids)
            oid_clause = f" OR oid IN ({oid_list})"
        verify_sql = (
            "SELECT datname || '|' || oid::text || '|' || pg_catalog.pg_get_userbyid(datdba) || '|' || datistemplate::text "
            "FROM pg_database "
            f"WHERE starts_with(datname, '{self.db_prefix}'){oid_clause} "
            "ORDER BY datname, oid;"
        )
        if session_error is None:
            rows, err_msg = self._query_db_identity_rows(verify_sql, timeout=30)
        else:
            # A snapshot taken while CREATE may still commit is not final.
            rows, err_msg = None, session_error
        residual = []
        residual_oids = set()
        unregistered_prefix = []
        created_oid_set = set(created_oids)
        if err_msg is not None:
            # An unavailable inventory is unknown, not an empty result.
            residual = None
            unregistered_prefix = None
            with self._lock:
                self._cleanup_errors.append(f"无法核验临时库最终状态: {err_msg}")
        else:
            for rec in rows:
                name = rec["name"]
                row_oid = rec["oid"]
                row_owner = rec["owner"]
                if row_oid in created_oid_set:
                    residual.append(name)
                    residual_oids.add(row_oid)
                else:
                    unregistered_prefix.append(f"{name}:{row_oid}:{row_owner}")
            if residual:
                with self._lock:
                    self._cleanup_errors.append(
                        f"清理后仍有本次建库残留: {', '.join(residual)}"
                    )
        with self._lock:
            errors = list(self._cleanup_errors)
            confirmed_drops = sorted(
                name for name, oid in created_snapshot.items()
                if rows is not None and name in self._dropped_dbs and oid not in residual_oids
            )
        return {
            "attempted_dbs": all_attempted,
            # These names convey no ownership, even when a matching name is visible.
            "unconfirmed_creates": unconfirmed,
            "create_sessions_drained": (session_error is None) if unconfirmed else None,
            "confirmed_dropped_dbs": confirmed_drops,
            "zero_residual_verified": residual == [] and not errors and not unconfirmed,
            "created_dbs": sorted(created_snapshot),
            "created_db_oids": {k: created_snapshot[k] for k in sorted(created_snapshot)},
            "residual_dbs": residual,
            "unregistered_prefix_dbs": unregistered_prefix,
            "cleanup_errors": errors,
        }


def format_cmd_redacted(cmd):
    return redact_secrets(" ".join(shlex.quote(str(x)) for x in cmd))
