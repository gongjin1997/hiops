USER = os.environ["PG_USER"]


def pg_env(runtime):
    env = service_env(runtime)
    env.update(PGCONNECT_TIMEOUT="5", PGSSLMODE="prefer")
    if runtime is not None:
        env["PGPASSFILE"] = str(runtime / "pgpass")
    return env
