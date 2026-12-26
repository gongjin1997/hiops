package node

import (
	"context"
	"net/http"
	"strings"

	"hiops/internal/cmdb/hostref"
	"hiops/internal/httpx"
)

// RequireHostsInEnvironment verifies every host against the environment's
// nodes, then its inventory, then (if given) its own CMDB. It reports all
// invalid references together so the caller can reject the whole operation.
func RequireHostsInEnvironment(ctx context.Context, q hostref.Querier, envID string, hosts []string, envQ ...hostref.Querier) error {
	envID = strings.TrimSpace(envID)
	if envID == "" || len(hosts) == 0 {
		return nil
	}
	var envDB hostref.Querier
	if len(envQ) != 0 {
		envDB = envQ[0]
	}
	matches, err := hostref.Lookup(ctx, q, envID, hosts, envDB)
	if err != nil {
		return err
	}
	var problems []string
	for _, m := range matches {
		var reason string
		switch {
		case m.ID == "":
			reason = "不存在或不属于当前环境"
		case m.Retired:
			reason = "已退服"
		case m.Disabled:
			reason = "已停用"
		default:
			continue
		}
		problems = append(problems, m.Ref+"（"+reason+"）")
	}
	if len(problems) > 0 {
		return &httpx.ReleaseError{
			Status:  http.StatusUnprocessableEntity,
			Message: "以下目标主机不属于当前环境或不可用：" + strings.Join(problems, "、"),
		}
	}
	return nil
}
