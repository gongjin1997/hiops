package store

const (
	// 过渡期旧接口路径前缀（供底层不依赖 httpx 的包使用，P8-01 删除）
	LegacyURLPrefix = "/liveops"

	// 过渡期外部制品源标识（P3-05 / P3-08 删除）
	LegacyExternalArtifactSource = "CloudDragon"
)
