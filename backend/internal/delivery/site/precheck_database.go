package site

import (
	"context"
	"fmt"
	"strings"

	"hiops/internal/delivery/version"
)

// Probe each declared connection once, including product-wide connections.
func (in *precheckInputs) checkDatabases(ctx context.Context, pv version.ProductVersion, addItem func(category, host, svc, name, status, message string, details any)) {
	for _, svc := range in.plan.services {
		if svc.Connection == "" && strings.TrimSpace(svc.SQLFile) == "" {
			continue
		}
		if _, declared := version.ResolveServiceConnection(pv, svc); !declared {
			addItem("connectivity_db", "", svc.Name, "数据库连接声明检查", PrecheckFailed, "请在交付清单中指定服务使用的数据库连接", nil)
		}
	}
	for _, conn := range in.plan.connections {
		name := conn.Name
		label := fmt.Sprintf("数据库连接检查（%s）", name)
		details := map[string]any{"connection": name}
		c, found := in.plan.databases[name]
		switch {
		case !found:
			addItem("database_registration", "", "", label, PrecheckFailed, fmt.Sprintf("本环境未登记数据库连接「%s」", name), details)
		case c.Ping(ctx) != nil:
			addItem("connectivity_db", "", "", label, PrecheckFailed, "已登记的数据库连接测试失败", details)
		default:
			addItem("connectivity_db", "", "", label, PrecheckPassed, "已登记的数据库连接测试通过", details)
		}
	}
}
