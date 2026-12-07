package platform

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
)

// Sample assets belong to a dedicated environment managed through regular LiveOps authorization.
func seedDemo(ctx context.Context, tx *sql.Tx) error {
	token := os.Getenv("LIVEOPS_DEMO_TOKEN")
	if len(token) < 32 {
		return errors.New("体验空间需要至少 32 字符的 LIVEOPS_DEMO_TOKEN")
	}
	var marker string
	err := tx.QueryRowContext(ctx, "INSERT INTO bootstrap_keys VALUES('demo-resources-v1') ON CONFLICT DO NOTHING RETURNING key").Scan(&marker)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO projects(id,name) VALUES('demo','演示环境')"); err != nil {
		return err
	}
	var adminID string
	err = tx.QueryRowContext(ctx, `SELECT u.id FROM users u WHERE u.is_admin AND `+activeLocalAccount+`
		ORDER BY (u.id='initial-admin') DESC,u.id LIMIT 1`).Scan(&adminID)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("初始化演示环境需要一名已启用的 LiveOps 平台管理员")
	}
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO memberships VALUES('demo',$1,'admin')", adminID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO nodes(id,project_id,name,environment,address,token_hash) VALUES('demo-local','demo','relay-local-01','staging','本机节点',$1)", tokenDigest(token)); err != nil {
		return err
	}
	for _, env := range []string{"staging", "production"} {
		cfg := "cfg-" + env
		content := fmt.Sprintf("{\n  \"environment\": \"%s\",\n  \"logLevel\": \"info\"\n}\n", env)
		if _, err = tx.ExecContext(ctx, "INSERT INTO config_sets(id,project_id,name,environment,current_version) VALUES($1,'demo','app-settings',$2,1)", cfg, env); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO config_versions(id,project_id,config_id,name,version,content,environment) VALUES($1,'demo',$2,'app-settings',1,$3,$4)", cfg+"-1", cfg, content, env); err != nil {
			return err
		}
	}
	for _, v := range []string{"1.0.0", "1.1.0"} {
		body := []byte("LiveOps release example " + v + "\n")
		if _, err = tx.ExecContext(ctx, "INSERT INTO artifacts(id,project_id,name,version,filename,sha256,body) VALUES($1,'demo','hello-relay',$2,'hello.txt',$3,$4)", "hello-"+v, v, tokenDigest(string(body)), body); err != nil {
			return err
		}
	}
	return audit(ctx, tx, "demo", "system", "environment.init", "体验节点、配置和示例软件包")
}
