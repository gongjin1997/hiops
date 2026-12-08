package store

// 过渡期旧数据库对象名称与前缀常量（表名、列名、索引、触发器、函数与环境 schema），P4-12 完成表改名与环境 schema 统一后删除本文件。
const (
	LegacyTablePrefix     = "liveops_"
	LegacyEnvSchemaPrefix = LegacyTablePrefix + "env_"
	// 过渡期旧接口路径前缀（供底层不依赖 httpx 的包使用，P8-01 删除）
	LegacyURLPrefix = "/liveops"

	// 过渡期旧表名与旧列名常量（P4-12 删除）
	LegacyTableObjectStoreConfig = "ops_obsconfig_t"
	LegacyColSourceStore         = "source_obs"
	LegacyColTargetStore         = "target_obs"
	LegacyColStoreRule           = "obs_rule"
	LegacyColRegistryRule        = "swr_rule"
	LegacyColStorePath           = "obs_path"

	// 过渡期外部制品源标识（P3-05 / P3-08 删除）
	LegacyExternalArtifactSource = "CloudDragon"
)
