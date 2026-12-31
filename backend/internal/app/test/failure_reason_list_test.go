package app_test

import "testing"

// 执行记录的列表里就写出为什么失败：取第一个出错目标，没有目标报错的用整次执行的说明；成功的不写。
func TestExecutionListFailureReasonPostgres(t *testing.T) {
	s, h, admin, _ := enrollmentFixture(t)
	db := mainEnvDB(t, s)
	if _, err := db.Exec(`INSERT INTO exec_runs(id,environment_id,kind,parent_run_id,name,status,error_message,created_at) VALUES
 ('script','main','operation','','脚本','failed','第 2 步失败','2026-12-01T10:00:00Z'),
 ('refused','main','operation','','拒绝','failed','执行账号不存在','2026-12-01T09:00:00Z'),
 ('fine','main','operation','','正常','succeeded','','2026-12-01T08:00:00Z');
 INSERT INTO exec_steps(id,run_id,step_key,executor_type,position,status) VALUES
 ('two','script','two','script',2,'failed'),('one','script','one','script',1,'succeeded'),('ok','fine','ok','script',1,'succeeded');
 INSERT INTO exec_targets(id,run_id,step_id,target_key,ordinal,status,error_message) VALUES
 ('b','script','two','app-02',2,'failed','另一台的错误'),
 ('a','script','two','app-01',1,'failed',E'节点运维脚本失败 starting\nError: port 8080 already in use\nexit status 1'),
 ('w','script','one','app-01',1,'succeeded','以前的错误'),
 ('f','fine','ok','app-01',1,'succeeded','重试前的错误')`); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Items []struct{ ID, Reason string }
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/executions?limit=10", nil, admin, 200, &got)
	want := map[string]string{"script": "Error: port 8080 already in use", "refused": "执行账号不存在", "fine": ""}
	if len(got.Items) != len(want) {
		t.Fatalf("items: %v", got.Items)
	}
	for _, item := range got.Items {
		if item.Reason != want[item.ID] {
			t.Errorf("%s: got %q, want %q", item.ID, item.Reason, want[item.ID])
		}
	}
}
