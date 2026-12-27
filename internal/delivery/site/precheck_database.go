package site

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/delivery/version"
	"hiops/internal/deploy/sqlstep"
	"hiops/internal/outbound"
)

type databaseTarget struct {
	url, user, password string
}

// Use the same precedence as sqlTool. An explicit service key, even a
// blank one, shadows the environment after applying defaults in each scope.
func connectionTarget(params map[string]string, service string, conn version.ConnectionSpec) databaseTarget {
	get := func(key string) string {
		if key == "" {
			return ""
		}
		if service != "" {
			if v, ok := params[paramLookupKey("service", service, key)]; ok {
				return v
			}
		}
		return params[paramLookupKey("environment", "", key)]
	}
	return databaseTarget{
		url:      strings.TrimSpace(get(conn.URLParam)),
		user:     strings.TrimSpace(get(conn.UserParam)),
		password: get(conn.PasswordParam),
	}
}

// Resolve each service as a unit. One connection name can describe several
// databases. Reuse a probe only for an identical URL and credentials within
// this precheck. Never put those values or driver errors in the report.
func (in *precheckInputs) checkDatabases(ctx context.Context, pv version.ProductVersion, addItem func(category, host, svc, name, status, message string, details any)) {
	params := ResolveParamDefaults(in.plan.params, pv.Parameters)
	services := make(map[string][]string)
	var fallback version.ConnectionSpec
	var legacy []string
	for _, svc := range in.services {
		if svc.Connection == "" && strings.TrimSpace(svc.SQLFile) == "" {
			continue
		}
		if conn, declared := version.ResolveServiceConnection(pv, svc); declared {
			services[conn.Name] = append(services[conn.Name], svc.Name)
		} else {
			fallback = conn
			legacy = append(legacy, svc.Name)
		}
	}
	probed := make(map[databaseTarget]bool)
	check := func(conn version.ConnectionSpec, service string) {
		target := connectionTarget(params, service, conn)
		label := fmt.Sprintf("数据库连接检查（%s）", conn.Name)
		details := map[string]any{"connection": conn.Name}
		if target.url == "" {
			details["urlParam"] = conn.URLParam
			addItem("connectivity_db", "", service, label, PrecheckFailed, fmt.Sprintf("连接 %s 缺少参数 %s", conn.Name, conn.URLParam), details)
			return
		}
		passed, found := probed[target]
		if !found {
			passed = probePostgresConnectivity(ctx, target.url, target.user, target.password) == nil
			probed[target] = passed
		}
		if passed {
			addItem("connectivity_db", "", service, label, PrecheckPassed, fmt.Sprintf("数据库 %s（PostgreSQL）连通性校验通过", conn.Name), details)
		} else {
			addItem("connectivity_db", "", service, label, PrecheckFailed, fmt.Sprintf("数据库 %s 不可连通，请核对连接参数和网络", conn.Name), details)
		}
	}
	for _, conn := range pv.Connections {
		if name := conn.RegisteredName(); name != "" {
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
			continue
		}
		if len(services[conn.Name]) == 0 {
			// Keep checking declared connections without an associated service.
			check(conn, "")
		}
		for _, service := range services[conn.Name] {
			check(conn, service)
		}
	}
	if len(legacy) > 0 {
		addItem("connectivity_db", "", "", "数据库连接声明检查", PrecheckWarning, "服务未指定数据库连接，使用兼容参数", nil)
	} else if len(pv.Connections) == 0 {
		fallback, _ = version.ResolveServiceConnection(pv, version.ServiceSpec{})
		if connectionTarget(params, "", fallback).url != "" {
			legacy = []string{""}
		}
	}
	for _, service := range legacy {
		check(fallback, service)
	}
}

type precheckDialer struct{ ctx context.Context }

func (d precheckDialer) Dial(network, address string) (net.Conn, error) {
	ctx := d.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return d.DialContext(ctx, network, address)
}
func (d precheckDialer) DialTimeout(network, address string, timeout time.Duration) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(d.ctx, timeout)
	defer cancel()
	return d.DialContext(ctx, network, address)
}
func (d precheckDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	if ctx == nil {
		ctx = d.ctx
	}
	if ctx == nil {
		ctx = context.Background()
	}
	dialFn := outbound.DialContext(nil, outbound.Purpose{Name: "site-precheck-db"}, 5*time.Second)
	return dialFn(ctx, network, address)
}

func probePostgresConnectivity(ctx context.Context, rawURL, user, pass string) error {
	dsn, err := sqlstep.TargetDSN(rawURL, user, pass)
	if err != nil {
		return err
	}
	connector, err := pq.NewConnector(dsn)
	if err != nil {
		return err
	}
	connector.Dialer(precheckDialer{ctx: ctx})
	db := sql.OpenDB(connector)
	defer db.Close()
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return db.PingContext(pingCtx)
}
