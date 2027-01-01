# Redis 单机方案

安装与检查脚本由 HiOps 编写。`redis.conf` 是 [open-hand/middleware 的 Redis 角色](https://github.com/open-hand/middleware/tree/cadee774f088a567dfb95dcf0163290e44294807/roles/redis) 中 `templates/redis.conf.j2` 的单主机渲染结果，保留 128 个逻辑库、AOF 和每秒同步。上游 Copyright (c) 2019 setzero，随附原版 [Anti 996 License](LICENSE)。

容器方案将配置转换为固定版本的 Redis 官方容器启动参数。数据目录改为容器卷 `/data`。不执行上游的系统调优、时间同步、系统服务或防火墙任务，不使用上游的默认口令。演练方案只发布到主机回环地址，独立网络与数据卷均按端口命名。只供同一主机上的可信应用使用。

二进制方案使用独立的本地配置，监听回环地址，启用 AOF 并生成随机口令。`probe.py` 与容器方案共用只读检查，认证材料留在节点。需要跨主机或高可用时请登记现场方案。
