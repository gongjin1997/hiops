package store

// 过渡期旧数据库对象前缀常量（表名、索引、触发器、函数与环境 schema），P4-12 完成表改名与环境 schema 统一后删除本文件。
const (
	LegacyTablePrefix     = "liveops_"
	LegacyEnvSchemaPrefix = LegacyTablePrefix + "env_"
	// 过渡期旧接口路径前缀（供底层不依赖 httpx 的包使用，P8-01 删除）
	LegacyURLPrefix = "/liveops"
)
