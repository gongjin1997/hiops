package agentproto

// 发布任务有优先权。空闲时一次返回本节点待领的工作类型。
type ClaimReply struct {
	Work      *ReleaseWork `json:"work"`
	Pending   []string     `json:"pending"`
	StageRoot string       `json:"stageRoot,omitempty"`
}

const (
	PendingOperations        = "operations"
	PendingLifecycle         = "lifecycle"
	PendingInstalledServices = "installed-services"
	PendingPeerProbes        = "peer-probes"
)

// 服务控制和连通性检查在领取时清理过期租约，需定期巡检。
const FullPollEvery = 10
