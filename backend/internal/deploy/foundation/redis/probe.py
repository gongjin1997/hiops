# Read-only RESP2 checks shared by the container and binary profiles.
import socket
import sys
import time


def redis_info(sock, stream, section):
    sock.sendall(b"*2\r\n$4\r\nINFO\r\n$%d\r\n%s\r\n" % (len(section), section))
    line = stream.readline(32).rstrip(b"\r\n")
    if not line.startswith(b"$") or not line[1:].isdigit() or int(line[1:]) > 65536:
        sys.exit("Redis INFO 检查失败，请核对实例和账号权限")
    info = stream.read(int(line[1:]))
    if stream.read(2) != b"\r\n":
        sys.exit("Redis INFO 返回不完整")
    return dict(row.split(b":", 1) for row in info.splitlines() if b":" in row)


def redis_ready(host, port, password=None, managed_pid=None):
    if host != "127.0.0.1" or not 1024 <= port <= 65535:
        sys.exit("请填写本机地址和 1024 至 65535 的端口")
    for attempt in range(15):
        try:
            with socket.create_connection((host, port), timeout=2) as sock, sock.makefile("rb") as stream:
                if password:
                    sock.sendall(b"*2\r\n$4\r\nAUTH\r\n$%d\r\n%s\r\n" % (len(password), password))
                    if stream.readline(128) != b"+OK\r\n":
                        sys.exit("Redis 登录失败，请核对节点的连接凭据")
                sock.sendall(b"*1\r\n$4\r\nPING\r\n")
                answer = stream.readline(128)
                if answer.startswith(b"-LOADING"):
                    raise OSError()
                if answer.startswith(b"-NOAUTH"):
                    sys.exit("Redis 需要认证，请准备节点凭据或选择带认证的方案")
                if answer != b"+PONG\r\n":
                    sys.exit("Redis 未返回 PONG")
                server = redis_info(sock, stream, b"server")
                version = server.get(b"redis_version", b"")
                if server.get(b"redis_mode") != b"standalone" or not version.startswith(b"7.4."):
                    sys.exit("需要 Redis 7.4 单机实例")
                if redis_info(sock, stream, b"replication").get(b"role") != b"master":
                    sys.exit("Redis 当前为从库，请核对服务端口")
                if managed_pid is not None:
                    if not managed_pid.is_file() or managed_pid.is_symlink():
                        sys.exit("未找到 Redis 进程登记，请检查实例目录")
                    pid = managed_pid.read_bytes().strip()
                    if (not pid.isdigit() or server.get(b"process_id") != pid
                            or redis_info(sock, stream, b"persistence").get(b"aof_enabled") != b"1"):
                        sys.exit("Redis 进程或持久化设置与登记不符")
                print("Redis", version.decode("ascii", "replace"), "standalone, PONG on", port)
                return
        except OSError:
            if attempt == 14:
                sys.exit("无法连接 Redis，请检查端口与服务状态")
            time.sleep(1)
