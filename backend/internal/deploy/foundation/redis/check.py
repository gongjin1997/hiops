import os

redis_ready(os.environ["REDIS_HOST"], int(os.environ["REDIS_PORT"]))
