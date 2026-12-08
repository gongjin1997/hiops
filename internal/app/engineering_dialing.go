package app

import (
	"context"
	"database/sql"

	"hiops/internal/deploy"
	"hiops/internal/store"
)

func (s *Server) advanceEngineeringCheck(ctx context.Context, tx *sql.Tx, i engineeringItem, state, message string) error {
	if i.stage != "test" || i.runState == "cancelling" {
		return s.completeEngineering(ctx, tx, i, state, message, i.receipt)
	}
	if state == "success" && i.receipt["awaitScript"] == true {
		return s.runEngineeringScriptCheck(ctx, tx, i, i.receipt)
	}
	max := engineeringStageSeconds(i.config, i.stage, "maxtime")
	attempt := engineeringInt(i.receipt["attempt"])
	if state != "fail" || attempt < 1 || attempt >= max || max > 604800/engineeringPollSeconds(i) {
		return s.completeEngineering(ctx, tx, i, state, message, i.receipt)
	}
	const summary = "拨测结果失败，等待下一次检查"
	_, err := tx.ExecContext(ctx, `UPDATE `+store.LegacyTablePrefix+`engineering_items SET
 state='waiting',due=clock_timestamp()+make_interval(secs=>$3::double precision),deadline=NULL,detail=$4
 WHERE run_id=$1 AND service=$2`, i.run, i.service, engineeringPollSeconds(i), summary)
	if err != nil {
		return err
	}
	return writeEngineeringLog(ctx, tx, i.service, i.stage, "create", summary, i.actor, i.receipt)
}

func (s *Server) runEngineeringScriptCheck(ctx context.Context, tx *sql.Tx, i engineeringItem, receipt portalInput) error {
	script := mapField(mapField(mapField(i.config, i.stage), "config"), "scriptTest")
	app := portalText(script, "appId")
	if app == "" {
		app = s.legacyAppID()
	}
	serviceApp := portalText(i.config, "app")
	if app != s.legacyAppID() && app != serviceApp {
		return s.completeEngineering(ctx, tx, i, "fail", "拨测脚本不属于已登记应用", receipt)
	}
	if err := authorizeChange(ctx, tx, s.legacyProject(), i.actor, "operator"); err != nil {
		return s.completeEngineering(ctx, tx, i, "fail", "提交人的环境权限已撤销", receipt)
	}
	if err := allowDeploy(ctx, tx, s.legacyProject(), serviceApp, i.actor); err != nil {
		return s.completeEngineering(ctx, tx, i, "fail", "提交人的应用部署权限已撤销", receipt)
	}
	if _, err := tx.ExecContext(ctx, "SAVEPOINT run_test_model"); err != nil {
		return err
	}
	id, status, err := deploy.RunDeliveryModelWithRuntime(ctx, tx, app, i.actor, portalText(script, "testScriptId"),
		portalText(i.config, "name")+"测试", app, splitEngineeringInput(script["serviceConfig"]), s.runtimeDeliveryScope(i))
	if err != nil {
		if _, restore := tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT run_test_model"); restore != nil {
			return restore
		}
		return s.completeEngineering(ctx, tx, i, "fail", "无法发起所选模板的拨测", receipt)
	}
	delete(receipt, "awaitScript")
	results, _ := receipt["checks"].([]any)
	receipt["checks"] = append(results, portalInput{"provider": "appDeploy", "jobId": id, "appId": app, "status": status})
	return s.scheduleEngineeringWatch(ctx, tx, i, receipt, "等待脚本作业回执")
}
