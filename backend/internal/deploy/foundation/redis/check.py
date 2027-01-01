# Read-only checks for new and existing local Redis instances.
import os
import socket
import sys
import time

host, raw = os.environ["REDIS_HOST"], os.environ["REDIS_PORT"]
if host != "127.0.0.1" or not (raw.isdecimal() and str(int(raw)) == raw and 1024 <= int(raw) <= 65535):
    sys.exit("Expected 127.0.0.1 and an unprivileged Redis port")
for attempt in range(10):
    try:
        with socket.create_connection((host, int(raw)), timeout=2) as sock, sock.makefile("rb") as stream:
            sock.sendall(b"*1\r\n$4\r\nPING\r\n")
            answer = stream.readline(128)
            if answer.startswith(b"-NOAUTH"):
                sys.exit("Authentication required. Use a site-specific readiness script.")
            if answer != b"+PONG\r\n":
                sys.exit("Redis did not return PONG")
            sock.sendall(b"*2\r\n$4\r\nINFO\r\n$6\r\nserver\r\n")
            header = stream.readline(32).rstrip(b"\r\n")
            if not header.startswith(b"$") or not header[1:].isdigit() or int(header[1:]) > 65536:
                sys.exit("Redis INFO server failed")
            info = stream.read(int(header[1:]))
            if stream.read(2) != b"\r\n" or b"redis_mode:standalone\r\n" not in info or b"redis_version:7.4." not in info:
                sys.exit("Expected Redis 7.4 standalone")
        print("Redis 7.4 standalone, PONG on " + host + ":" + raw)
        break
    except OSError:
        if attempt == 9:
            sys.exit("Cannot reach Redis. Check the selected host and port.")
        time.sleep(1)
