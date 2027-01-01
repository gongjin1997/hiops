runtime = managed_runtime(ROOT, "postgresql", PORT)
if runtime is not None:
    owned(runtime / "pgpass")

env = pg_env(runtime)
target = ["-h", HOST, "-p", PORT, "-d", "postgres", "-U", USER]
invoke([pg_command(runtime, "pg_isready"), "-q", "-t", "5"] + target,
       "PostgreSQL 没有就绪，请检查端口和运行状态", env)
result = invoke([pg_command(runtime, "psql"), "-X", "-w", "-Atq", "-v", "ON_ERROR_STOP=1"] +
                target + ["-c", "SELECT 1,current_setting('server_version_num'),pg_is_in_recovery()"],
                "登录或只读查询失败，请核对账号和执行账号的 pgpass 文件", env)
row = result.stdout.decode("ascii", "replace").strip().split("|")
require(len(row) == 3 and row[0] == "1" and row[1].isdigit()
        and int(row[1]) // 10000 == int(VERSION.split(".")[0]) and row[2] == "f",
        "需要 PostgreSQL " + VERSION.split(".")[0] + " 主库，请核对连接的实际实例")
print("PostgreSQL ready, server_version_num", row[1], "SELECT 1 OK")
