def verify_redis(runtime):
    if runtime is None:
        password = HOME / ".config" / "hiops" / f"redis-{PORT}.password"
        credential = None
        if os.path.lexists(str(password)):
            owned(password)
            credential = password.read_bytes().rstrip(b"\r\n")
            require(credential, "外部 Redis 连接凭据不能为空")
        redis_ready(HOST, PORT, credential)
        return
    path = runtime / "redis.auth"
    owned(path)
    config = path.read_bytes().split()
    require(len(config) == 2 and config[0] == b"requirepass", "请检查本地 Redis 连接凭据")
    redis_ready(HOST, PORT, config[1], runtime / "redis.pid")
