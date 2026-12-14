package observe

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strconv"

	"hiops/internal/httpx"
	"hiops/internal/openapi"
)

const (
	maxIncidentActionBodyBytes = 2 << 20
	minIncidentRevision        = 1
	maxIncidentRevision        = 2147483647
)

var safeIncidentFieldName = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,64}$`)

func init() {
	const canonicalPath = "/environments/{project}/incidents/{incident}/actions"
	schemas := map[string]any{}
	openapi.ReflectSchema(IncidentActionRequest{}, schemas)
	openapi.ReflectSchema(IncidentActionView{}, schemas)
	openapi.RegisterFragment(openapi.Fragment{
		Name:    "observe_incident_actions_v1",
		Schemas: schemas,
		Operations: map[string]openapi.OperationOverride{
			"POST " + canonicalPath: {
				RequestSchema:  "IncidentActionRequest",
				ResponseSchema: "IncidentActionView",
				Description:    "对当前环境的告警执行确认接手（ack，open → acknowledged）或关闭（close，open/acknowledged → closed），按 revision 乐观锁防并发覆盖，并在同一事务写入告警历史与审计记录。",
			},
		},
	})
}

// IncidentActionRequest is the request payload for POST
// /environments/{project}/incidents/{incident}/actions (P5-24 G01/G05).
type IncidentActionRequest struct {
	Action   string `json:"action" label:"处置动作" desc:"告警处置动作，可选 ack（确认接手）或 close（关闭告警）" required:"true" enum:"ack,close"`
	Revision int    `json:"revision" label:"当前修订版本" desc:"乐观锁期望的告警当前修订版本号（须为 1 至 2147483647 的正整数，版本不匹配返回 409）" required:"true" minimum:"1" maximum:"2147483647"`
	Reason   string `json:"reason" label:"处置说明" desc:"告警确认或关闭的处置依据（必填，记入告警历史）；按 UTF-8 字节计量：去除首尾空白后不少于 3 字节、原字符串不超过 2400 字节且禁止 NUL 字符（非 Unicode 字符数约束）" required:"true"`
}

// IncidentActionView is the response payload for POST
// /environments/{project}/incidents/{incident}/actions (P5-24 G01).
type IncidentActionView struct {
	ID       int64  `json:"id" label:"告警编号" desc:"被处置告警的唯一数字编号" required:"true" minimum:"1"`
	State    string `json:"state" label:"处置后状态" desc:"告警执行动作后的最新状态（acknowledged 或 closed）" required:"true" enum:"acknowledged,closed"`
	Revision int    `json:"revision" label:"新修订版本" desc:"告警状态变更后递增的新修订版本号" required:"true" minimum:"1"`
}

var allowedIncidentActionFields = map[string]bool{
	"action":   true,
	"revision": true,
	"reason":   true,
}

func decodeIncidentActionJSONObject(w http.ResponseWriter, r *http.Request) (map[string]json.RawMessage, map[string]bool, bool) {
	if r.Body == nil {
		httpx.Fail(w, http.StatusBadRequest, "请求内容无效")
		return nil, nil, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxIncidentActionBodyBytes)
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
	fields, dups, ok := parseIncidentObjectMembers(trimmed)
	if !ok {
		httpx.Fail(w, http.StatusBadRequest, "请求内容无效")
		return nil, nil, false
	}
	return fields, dups, true
}

func parseIncidentObjectMembers(trimmed []byte) (map[string]json.RawMessage, map[string]bool, bool) {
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

func isIncidentJSONNull(raw json.RawMessage) bool {
	return len(raw) == 0 || bytes.Equal(raw, []byte("null"))
}

func parseStrictIncidentInt(raw json.RawMessage) (int64, bool) {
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

func decodeIncidentActionRequest(w http.ResponseWriter, r *http.Request) (IncidentActionRequest, httpx.FieldErrors, map[string]bool, bool) {
	raw, dups, ok := decodeIncidentActionJSONObject(w, r)
	if !ok {
		return IncidentActionRequest{}, httpx.FieldErrors{}, nil, false
	}
	var in IncidentActionRequest
	var fe httpx.FieldErrors
	skip := make(map[string]bool)

	if dups["action"] {
		fe.Add("action", "请求包含重复字段")
		skip["action"] = true
	} else if val, exists := raw["action"]; !exists || isIncidentJSONNull(val) {
		fe.Add("action", "请选择处置动作（ack 或 close）")
		skip["action"] = true
	} else {
		var s string
		if err := json.Unmarshal(val, &s); err != nil {
			fe.Add("action", "处置动作必须为字符串")
			skip["action"] = true
		} else {
			in.Action = s
		}
	}

	if dups["revision"] {
		fe.Add("revision", "请求包含重复字段")
		skip["revision"] = true
	} else if val, exists := raw["revision"]; !exists || isIncidentJSONNull(val) {
		fe.Add("revision", "请填写当前修订版本")
		skip["revision"] = true
	} else {
		n, ok := parseStrictIncidentInt(val)
		if !ok || n < minIncidentRevision || n > maxIncidentRevision {
			fe.Add("revision", "当前修订版本必须为不小于 1 的整数")
			skip["revision"] = true
		} else {
			in.Revision = int(n)
		}
	}

	if dups["reason"] {
		fe.Add("reason", "请求包含重复字段")
		skip["reason"] = true
	} else if val, exists := raw["reason"]; !exists || isIncidentJSONNull(val) {
		fe.Add("reason", "请填写处置说明（去首尾空白后 UTF-8 不少于 3 字节、原串不超过 2400 字节且不含 NUL）")
		skip["reason"] = true
	} else {
		var s string
		if err := json.Unmarshal(val, &s); err != nil {
			fe.Add("reason", "处置说明必须为字符串")
			skip["reason"] = true
		} else {
			in.Reason = s
		}
	}

	var unknown []string
	for k := range raw {
		if !allowedIncidentActionFields[k] {
			unknown = append(unknown, k)
		}
	}
	sort.Strings(unknown)
	unsafeAdded := false
	for _, k := range unknown {
		if safeIncidentFieldName.MatchString(k) {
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

func validateIncidentActionRequest(fe *httpx.FieldErrors, in *IncidentActionRequest, skip map[string]bool) string {
	var next string
	if !skip["action"] {
		switch in.Action {
		case "ack":
			next = "acknowledged"
		case "close":
			next = "closed"
		default:
			fe.Add("action", "处置动作仅支持 ack 或 close")
		}
	}
	if !skip["revision"] {
		if in.Revision < minIncidentRevision || in.Revision > maxIncidentRevision {
			fe.Add("revision", "当前修订版本必须为不小于 1 的整数")
		}
	}
	if !skip["reason"] {
		if !httpx.ChangeReason(in.Reason) {
			fe.Add("reason", "处置说明须满足去首尾空白后 UTF-8 不少于 3 字节、原串不超过 2400 字节且不含 NUL 字符")
		}
	}
	return next
}
