package peerprobe

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strconv"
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

var safePeerPermitFieldName = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,64}$`)

func init() {
	const canonicalPath = "/environments/{project}" + peerProbePermitPath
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
			"POST /environments/{project}" + peerProbeStartPath: {
				RequestSchema:  "PeerProbePermitRequest",
				ResponseSchema: "PeerProbeStatusView",
				Description:    "按已授予的许可让源节点连接目标节点的 TCP 端口一次，受理后返回 202 和探测编号，用 GET /peer-probes/{id} 读结果；没有许可返回 404，源节点不在线、队列已满或登记刚变更返回 409。",
			},
			"GET /environments/{project}" + peerProbeStatusPath: {
				ResponseSchema: "PeerProbeStatusView",
				Description:    "读取一次节点间连通性探测的状态；排队超过 30 秒没人领取或领取后租约过期的显示为 expired。",
			},
		},
	})
}

// PeerProbePermitRequest is the request payload for PUT and DELETE
// /environments/{project}/nodes/{source}/peer-permits (P5-24 G01/G05).
type PeerProbePermitRequest struct {
	TargetNode string `json:"targetNode" label:"目标节点编号" desc:"同环境内的目标节点编号（不能与源节点相同），须以字母或数字开头并仅含字母、数字、点、下划线或短横线，长度 1 至 128 个字符" required:"true" minLength:"1" maxLength:"128" pattern:"^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$"`
	Port       int    `json:"port" label:"目标端口" desc:"允许或撤销连通性探测的目标 TCP 端口号，范围 1 至 65535" required:"true" minimum:"1" maximum:"65535"`
}

// PeerProbePermitView is the response payload for PUT and DELETE
// /environments/{project}/nodes/{source}/peer-permits (P5-24 G01).
type PeerProbePermitView struct {
	SourceNode string `json:"sourceNode" label:"源节点编号" desc:"发起连通性探测的源节点唯一编号" required:"true"`
	TargetNode string `json:"targetNode" label:"目标节点编号" desc:"被允许或撤销探测的目标节点唯一编号" required:"true"`
	Port       int    `json:"port" label:"目标端口" desc:"连通性探测许可对应的目标 TCP 端口号（1 至 65535）" required:"true" minimum:"1" maximum:"65535"`
	Enabled    bool   `json:"enabled" label:"许可生效状态" desc:"节点间探测许可当前是否启用（PUT 为 true，DELETE 为 false）" required:"true"`
}

var allowedPeerPermitFields = map[string]bool{
	"targetNode": true,
	"port":       true,
}

func decodePeerPermitJSONObject(w http.ResponseWriter, r *http.Request) (map[string]json.RawMessage, map[string]bool, bool) {
	if r.Body == nil {
		httpx.Fail(w, http.StatusBadRequest, "请求内容无效")
		return nil, nil, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxPeerProbePermitBodyBytes)
	dec := json.NewDecoder(r.Body)
	var raw json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "请求内容无效")
		return nil, nil, false
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		httpx.Fail(w, http.StatusBadRequest, "请求包含额外内容")
		return nil, nil, false
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		httpx.FailField(w, "body", "请求体须为有效的 JSON 对象")
		return nil, nil, false
	}
	fields, dups, ok := parsePeerPermitObjectMembers(trimmed)
	if !ok {
		httpx.Fail(w, http.StatusBadRequest, "请求内容无效")
		return nil, nil, false
	}
	return fields, dups, true
}

func parsePeerPermitObjectMembers(trimmed []byte) (map[string]json.RawMessage, map[string]bool, bool) {
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, nil, false
	}
	objDec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := objDec.Token()
	if err != nil {
		return nil, nil, false
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, nil, false
	}
	fields := make(map[string]json.RawMessage)
	dups := make(map[string]bool)
	for objDec.More() {
		keyTok, err := objDec.Token()
		if err != nil {
			return nil, nil, false
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, nil, false
		}
		var val json.RawMessage
		if err := objDec.Decode(&val); err != nil {
			return nil, nil, false
		}
		if _, exists := fields[key]; exists {
			dups[key] = true
			continue
		}
		fields[key] = bytes.TrimSpace(val)
	}
	if _, err := objDec.Token(); err != nil {
		return nil, nil, false
	}
	return fields, dups, true
}

func isPeerPermitJSONNull(raw json.RawMessage) bool {
	return len(raw) == 0 || bytes.Equal(raw, []byte("null"))
}

func parseStrictJSONInt(raw json.RawMessage) (int64, bool) {
	s := string(bytes.TrimSpace(raw))
	if s == "" {
		return 0, false
	}
	start := 0
	if s[0] == '-' {
		if len(s) == 1 {
			return 0, false
		}
		start = 1
	}
	for i := start; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

func decodePeerProbePermitRequest(w http.ResponseWriter, r *http.Request) (PeerProbePermitRequest, httpx.FieldErrors, map[string]bool, bool) {
	raw, dups, ok := decodePeerPermitJSONObject(w, r)
	if !ok {
		return PeerProbePermitRequest{}, httpx.FieldErrors{}, nil, false
	}
	var in PeerProbePermitRequest
	var fe httpx.FieldErrors
	skip := make(map[string]bool)

	if dups["targetNode"] {
		fe.Add("targetNode", "请求包含重复字段")
		skip["targetNode"] = true
	} else if val, exists := raw["targetNode"]; !exists || isPeerPermitJSONNull(val) {
		fe.Add("targetNode", "请填写目标节点编号")
		skip["targetNode"] = true
	} else {
		var s string
		if err := json.Unmarshal(val, &s); err != nil {
			fe.Add("targetNode", "目标节点编号必须为字符串")
			skip["targetNode"] = true
		} else {
			in.TargetNode = s
		}
	}

	if dups["port"] {
		fe.Add("port", "请求包含重复字段")
		skip["port"] = true
	} else if val, exists := raw["port"]; !exists || isPeerPermitJSONNull(val) {
		fe.Add("port", "请填写目标端口")
		skip["port"] = true
	} else {
		n, ok := parseStrictJSONInt(val)
		if !ok || n < minPeerProbePort || n > maxPeerProbePort {
			fe.Add("port", "目标端口必须为 1 至 65535 的整数")
			skip["port"] = true
		} else {
			in.Port = int(n)
		}
	}

	var unknown []string
	for k := range raw {
		if !allowedPeerPermitFields[k] {
			unknown = append(unknown, k)
		}
	}
	sort.Strings(unknown)
	unsafeAdded := false
	for _, k := range unknown {
		if safePeerPermitFieldName.MatchString(k) {
			fe.Add(k, "不支持该字段")
			continue
		}
		if !unsafeAdded {
			fe.Add("body", "请求包含不支持的字段")
			unsafeAdded = true
		}
	}

	return in, fe, skip, true
}

func validatePeerProbePermitRequest(fe *httpx.FieldErrors, source string, in *PeerProbePermitRequest, skip map[string]bool) {
	sourceValid := true
	if strings.TrimSpace(source) == "" {
		fe.Add("source", "源节点编号不能为空")
		sourceValid = false
	} else if !agentproto.ValidPeerProbeTarget(source) {
		fe.Add("source", "源节点编号格式无效，须以字母或数字开头且仅含字母、数字、点、下划线或短横线，长度 1 至 128 个字符")
		sourceValid = false
	}

	if !skip["targetNode"] {
		if strings.TrimSpace(in.TargetNode) == "" {
			fe.Add("targetNode", "请填写目标节点编号")
		} else if !agentproto.ValidPeerProbeTarget(in.TargetNode) {
			fe.Add("targetNode", "目标节点编号格式无效，须以字母或数字开头且仅含字母、数字、点、下划线或短横线，长度 1 至 128 个字符")
		} else if sourceValid && in.TargetNode == source {
			fe.Add("targetNode", "目标节点不能与源节点相同")
		}
	}

	if !skip["port"] {
		if in.Port < minPeerProbePort || in.Port > maxPeerProbePort {
			fe.Add("port", "目标端口必须为 1 至 65535 的整数")
		}
	}
}
