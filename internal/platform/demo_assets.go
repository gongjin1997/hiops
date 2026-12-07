package platform

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

func seedDemoCatalog(ctx context.Context, tx *sql.Tx, gateway bool) error {
	var key string
	e := tx.QueryRowContext(ctx, "INSERT INTO bootstrap_keys VALUES('demo-catalog-v2') ON CONFLICT DO NOTHING RETURNING key").Scan(&key)
	if e != nil && !errors.Is(e, sql.ErrNoRows) {
		return e
	}
	if e == nil {
		if _, e = tx.ExecContext(ctx, `INSERT INTO inventory_groups(project_id,id,tree,parent_id,name) VALUES('demo','example-biz','business',NULL,'示例业务'),('demo','example-region','resource',NULL,'本地环境');
 INSERT INTO inventory_models(project_id,id,name,fields) VALUES('demo','example-host','应用主机','[{"key":"owner","type":"text","required":true}]');
 INSERT INTO inventory_assets(project_id,id,model_id,name,external_key,environment,business_group,resource_group,node_id,attrs) VALUES('demo','example-local','example-host','本机交付节点','local-host','staging','example-biz','example-region','demo-local','{"owner":"交付团队"}');
 INSERT INTO parameter_sets(project_id,environment,tag,revision,body) VALUES('demo','staging','runtime',1,'{"logLevel":"info","enabled":true}');
 INSERT INTO parameter_history(project_id,environment,tag,revision,body,actor) VALUES('demo','staging','runtime',1,'{"logLevel":"info","enabled":true}','system');
 INSERT INTO inventory_history(project_id,object_id,actor,action,reason,revision) SELECT 'demo',v.id,'system',v.action,'首次初始化本地演示环境',1 FROM (VALUES('example-host','model.create'),('example-biz','group.create'),('example-region','group.create'),('example-local','asset.create'))v(id,action)`); e != nil {
			return e
		}
		if _, e = tx.ExecContext(ctx, "INSERT INTO project_apps(project_id,slug,name) VALUES('demo','hello-relay','示例服务') ON CONFLICT DO NOTHING"); e != nil {
			return e
		}
		spec := flowSpec{Name: "预发布安装与验收", Steps: []flowNode{{Key: "install", Kind: "deploy", Release: &releaseInput{Name: "安装示例服务", Application: "hello-relay", Environment: "staging", ArtifactID: "hello-1.1.0", ConfigVersionID: "cfg-staging-1", NodeIDs: []string{"demo-local"}}}, {Key: "review", Kind: "checkpoint", After: []string{"install"}}}}
		if e = spec.normalize(); e != nil {
			return e
		}
		raw, _ := json.Marshal(spec)
		if _, e = tx.ExecContext(ctx, "INSERT INTO flow_templates VALUES('demo','demo-flow',$1,1)", spec.Name); e != nil {
			return e
		}
		if _, e = tx.ExecContext(ctx, "INSERT INTO flow_versions(project_id,template,revision,spec) VALUES('demo','demo-flow',1,$1)", string(raw)); e != nil {
			return e
		}
		if e = audit(ctx, tx, "demo", "system", "project.init", "本机资产、应用、参数和验收模板"); e != nil {
			return e
		}
	}
	if gateway {
		e = tx.QueryRowContext(ctx, "INSERT INTO bootstrap_keys VALUES('demo-gateway-v1') ON CONFLICT DO NOTHING RETURNING key").Scan(&key)
		if errors.Is(e, sql.ErrNoRows) {
			return nil
		}
		if e != nil {
			return e
		}
		_, e = tx.ExecContext(ctx, `INSERT INTO gateway_rules(project_id,id,name,service,method,fixed_path,query_keys,per_minute,enabled) VALUES('demo','demo-health','平台就绪检查','platform','GET','/readyz','[]',60,true);
 INSERT INTO gateway_defaults VALUES('demo','demo-health') ON CONFLICT DO NOTHING`)
		if e != nil {
			return e
		}
	}
	return nil
}
