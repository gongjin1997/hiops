package peerprobe

import (
	"encoding/json"
	"net/http"
	"strings"

	"hiops/internal/agentproto"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
)

const (
	maxPeerProbePermitBodyBytes = 2 << 20
	minPeerProbePort            = 1
	maxPeerProbePort            = 65535
)

func init() {
	const canonicalPath = "/environments/{environment}" + PermitPath
	schemas := map[string]any{}
	openapi.ReflectSchema(PeerProbePermitRequest{}, schemas)
	openapi.ReflectSchema(PeerProbePermitView{}, schemas)
	openapi.ReflectSchema(PeerProbePermitList{}, schemas)
	openapi.ReflectSchema(PeerProbeStatusView{}, schemas)
	openapi.RegisterFragment(openapi.Fragment{
		Name:    "node_peer_permits_v1",
		Schemas: schemas,
		Operations: map[string]openapi.OperationOverride{
			"PUT " + canonicalPath: {
				RequestSchema:  "PeerProbePermitRequest",
				ResponseSchema: "PeerProbePermitView",
				Description:    "在当前环境授予或更新源节点到目标节点指定 TCP 端口的连通性探测许可；仅允许同环境内两个不同的已启用且具备有效 IP 地址的节点，重复授予按幂等更新处理并记审计。",
			},
			"DELETE " + canonicalPath: {
				RequestSchema:  "PeerProbePermitRequest",
				ResponseSchema: "PeerProbePermitView",
				Description:    "撤销当前环境源节点到目标节点指定 TCP 端口的连通性探测许可并记审计；请求体必填 targetNode 与 port，目标许可不存在时按幂等删除返回 enabled=false。",
			},
			"GET " + canonicalPath: {
				ResponseSchema: "PeerProbePermitList",
				Description:    "列出当前环境源节点的全部连通性探测许可，附源节点是否在线和每条许可最近一次检查的状态与时间；源节点不在当前环境时返回 404。",
			},
			"POST /environments/{environment}" + peerProbeStartPath: {
				RequestSchema:  "PeerProbePermitRequest",
				ResponseSchema: "PeerProbeStatusView",
				Description:    "按已授予的许可让源节点连接目标节点的 TCP 端口一次，受理后返回 202 和探测编号，用 GET /peer-probes/{id} 读结果；没有许可返回 404，源节点不在线、队列已满或登记刚变更返回 409。",
			},
			"GET /environments/{environment}" + StatusPath: {
				ResponseSchema: "PeerProbeStatusView",
				Description:    "读取一次节点间连通性探测的状态；排队超过 30 秒没人领取或领取后租约过期的显示为 expired。",
			},
		},
	})
}

// PeerProbePermitRequest is the request payload for PUT and DELETE
// /environments/{environment}/nodes/{source}/peer-permits (P5-24 G01/G05).
type PeerProbePermitRequest struct {
	TargetNode string `json:"targetNode" label:"目标节点编号" desc:"同环境内的目标节点编号（不能与源节点相同），须以字母或数字开头并仅含字母、数字、点、下划线或短横线，长度 1 至 128 个字符" required:"true" minLength:"1" maxLength:"128" pattern:"^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$"`
	Port       int    `json:"port" label:"目标端口" desc:"允许或撤销连通性探测的目标 TCP 端口号，范围 1 至 65535" required:"true" minimum:"1" maximum:"65535"`
}

// PeerProbePermitView is the response payload for PUT and DELETE
// /environments/{environment}/nodes/{source}/peer-permits (P5-24 G01).
type PeerProbePermitView struct {
	SourceNode string `json:"sourceNode" label:"源节点编号" desc:"发起连通性探测的源节点唯一编号" required:"true"`
	TargetNode string `json:"targetNode" label:"目标节点编号" desc:"被允许或撤销探测的目标节点唯一编号" required:"true"`
	Port       int    `json:"port" label:"目标端口" desc:"连通性探测许可对应的目标 TCP 端口号（1 至 65535）" required:"true" minimum:"1" maximum:"65535"`
	Enabled    bool   `json:"enabled" label:"许可生效状态" desc:"节点间探测许可当前是否启用（PUT 为 true，DELETE 为 false）" required:"true"`
}

// readPeerPermit 读出并校验一条许可；返回 false 时响应已经写好。
func readPeerPermit(w http.ResponseWriter, r *http.Request, source string) (PeerProbePermitRequest, bool) {
	var in PeerProbePermitRequest
	body, ok := httpx.ReadJSONObject(w, r, maxPeerProbePermitBodyBytes, false)
	if !ok {
		return in, false
	}
	const idRule = "格式无效，须以字母或数字开头且仅含字母、数字、点、下划线或短横线，长度 1 至 128 个字符"
	sourceValid := agentproto.ValidPeerProbeTarget(source)
	if strings.TrimSpace(source) == "" {
		body.Errors.Add("source", "源节点编号不能为空")
	} else if !sourceValid {
		body.Errors.Add("source", "源节点编号"+idRule)
	}
	target, _ := body.Text("targetNode", "目标节点编号必须为字符串")
	switch {
	case body.Bad("targetNode"):
	case strings.TrimSpace(target) == "":
		body.Reject("targetNode", "请填写目标节点编号")
	case !agentproto.ValidPeerProbeTarget(target):
		body.Reject("targetNode", "目标节点编号"+idRule)
	case sourceValid && target == source:
		body.Reject("targetNode", "目标节点不能与源节点相同")
	}
	in.TargetNode = target
	if raw, ok := body.Value("port"); ok {
		if json.Unmarshal(raw, &in.Port) != nil || in.Port < minPeerProbePort || in.Port > maxPeerProbePort {
			body.Reject("port", "目标端口必须为 1 至 65535 的整数")
		}
	} else if !body.Bad("port") {
		body.Reject("port", "请填写目标端口")
	}
	body.Only("targetNode", "port")
	return in, body.OK(w)
}
