package execution

import (
	"net/http"

	"hiops/internal/httpx"
)

// ReadActionInput decodes both execution and stack commands. Only an
// omitted selector may mean "all". A null, duplicate or misspelled
// selector must never expand the scope of a command. Stack endpoints
// additionally take the environment name for production confirmation.
func ReadActionInput(w http.ResponseWriter, r *http.Request, action string, confirmEnvironment *string) (ResolutionInput, bool) {
	obj, ok := httpx.ReadJSONObject(w, r, 64<<10, true)
	if !ok {
		return ResolutionInput{}, false
	}
	allowed := []string{"rationale"}
	var in ResolutionInput
	switch action {
	case "reconcile", "confirm-succeeded", "abandon":
		allowed = append(allowed, "targetId")
		in.TargetID = obj.Label("targetId", "目标编号", obj.Has("targetId"))
		fallthrough
	case "retry", "resume":
		allowed = append(allowed, "stepId")
		in.StepID = obj.Label("stepId", "步骤编号", obj.Has("stepId"))
	}
	if confirmEnvironment != nil {
		allowed = append(allowed, "confirmEnvironment")
		*confirmEnvironment = obj.Label("confirmEnvironment", "生产环境确认名称", false)
	}
	in.Rationale = obj.Label("rationale", "处理依据", false)
	obj.Only(allowed...)
	return in, obj.OK(w)
}
