package node

import (
	"context"
	"net/http"
	"strings"

	"hiops/internal/cmdb/hostref"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

// RequireHostsInEnvironment 汇总交付执行前未能唯一确认的目标主机。
func RequireHostsInEnvironment(ctx context.Context, db store.Queryer, envID string, hosts []string) error {
	matches, err := hostref.Lookup(ctx, db, envID, hosts)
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
		case m.Ambiguous:
			reason = "匹配到多个在用节点，请指定名称或编号"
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
