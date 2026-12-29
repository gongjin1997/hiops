package observe

import (
	"encoding/json"
	"net/http"

	"hiops/internal/httpx"
	"hiops/internal/openapi"
)

const (
	maxIncidentActionBodyBytes = 2 << 20
	minIncidentRevision        = 1
	maxIncidentRevision        = 2147483647
)

func init() {
	const canonicalPath = "/environments/{environment}/incidents/{incident}/actions"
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
// /environments/{environment}/incidents/{incident}/actions (P5-24 G01/G05).
type IncidentActionRequest struct {
	Action   string `json:"action" label:"处置动作" desc:"告警处置动作，可选 ack（确认接手）或 close（关闭告警）" required:"true" enum:"ack,close"`
	Revision int    `json:"revision" label:"当前修订版本" desc:"乐观锁期望的告警当前修订版本号（须为 1 至 2147483647 的正整数，版本不匹配返回 409）" required:"true" minimum:"1" maximum:"2147483647"`
	Reason   string `json:"reason,omitempty" label:"处置说明" desc:"告警确认或关闭的处置依据（选填，填写后记入告警历史）；按 UTF-8 字节计量：原字符串不超过 2400 字节且禁止 NUL 字符（非 Unicode 字符数约束）"`
}

// IncidentActionView is the response payload for POST
// /environments/{environment}/incidents/{incident}/actions (P5-24 G01).
type IncidentActionView struct {
	ID       int64  `json:"id" label:"告警编号" desc:"被处置告警的唯一数字编号" required:"true" minimum:"1"`
	State    string `json:"state" label:"处置后状态" desc:"告警执行动作后的最新状态（acknowledged 或 closed）" required:"true" enum:"acknowledged,closed"`
	Revision int    `json:"revision" label:"新修订版本" desc:"告警状态变更后递增的新修订版本号" required:"true" minimum:"1"`
}

func decodeIncidentActionRequest(w http.ResponseWriter, r *http.Request) (IncidentActionRequest, string, bool) {
	var in IncidentActionRequest
	body, ok := httpx.ReadJSONObject(w, r, maxIncidentActionBodyBytes, false)
	if !ok {
		return in, "", false
	}
	var hasAction bool
	in.Action, hasAction = body.Text("action", "处置动作必须为字符串")
	if !hasAction && !body.Bad("action") {
		body.Reject("action", "请选择处置动作（ack 或 close）")
	}
	if raw, present := body.Value("revision"); present {
		if json.Unmarshal(raw, &in.Revision) != nil || in.Revision < minIncidentRevision || in.Revision > maxIncidentRevision {
			body.Reject("revision", "当前修订版本必须为不小于 1 的整数")
		}
	} else if !body.Bad("revision") {
		body.Reject("revision", "请填写当前修订版本")
	}
	in.Reason, _ = body.Text("reason", "处置说明必须为字符串")
	body.Only("action", "revision", "reason")
	var next string
	if hasAction {
		switch in.Action {
		case "ack":
			next = "acknowledged"
		case "close":
			next = "closed"
		default:
			body.Reject("action", "处置动作仅支持 ack 或 close")
		}
	}
	if !body.Bad("reason") && !httpx.ChangeReason(in.Reason) {
		body.Reject("reason", "处置说明不能超过 2400 字节，也不能含空字符")
	}
	return in, next, body.OK(w)
}
