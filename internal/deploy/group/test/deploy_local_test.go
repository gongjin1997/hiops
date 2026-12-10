package group_test

import (
	"fmt"
	"hiops/internal/store"
	"net/http"
	"testing"

	"hiops/internal/deploy/contract"
)

func TestAppModelLocalControlDeployment(t *testing.T) {
	db := modelDB(t)
	mux := http.NewServeMux()
	registerGroupMux(mux, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, mux)

	base := call("POST", contract.Prefix+"/save", "owner", `{"amName":"基础控制","amVersion":"1","amType":"app","share":"N","steps":[{"stepType":"startStep","stepName":"继续部署"}]}`, "200").String("data")
	cluster := call("POST", contract.Prefix+"/save", "owner", fmt.Sprintf(`{"amName":"组合控制","amVersion":"1","amType":"cluster","share":"N","steps":[{"stepType":"app","stepName":"控制子作业","amType":"app","amId":%q,"stepParams":[]}]}`, base), "200").String("data")
	jobRequest := fmt.Sprintf(`{"amId":%q,"jobName":"部署控制步骤","regions":"global","timeOut":10}`, cluster)
	call("POST", contract.DeployPrefix+"/deployApp", "foreign", jobRequest, "201")
	job := call("POST", contract.DeployPrefix+"/deployApp", "owner", jobRequest, "200").String("jobId")
	if job == "" {
		t.Fatal("missing jobId")
	}
	var childID, childStatus, taskID, taskStatus, detail string
	if err := db.QueryRow(`
SELECT child.id, child.payload->>'status', task.id, task.payload->>'status',
       logs.payload#>>'{execResult,0,msg}'
FROM `+store.LegacyTablePrefix+`deployment_doc parent
JOIN `+store.LegacyTablePrefix+`deployment_doc child ON child.family='dp_appmodel_job_t'
  AND child.payload->>'parentId'=parent.id
JOIN `+store.LegacyTablePrefix+`deployment_doc task ON task.family='dp_appmodel_task_t'
  AND task.payload->>'jobId'=child.id
JOIN `+store.LegacyTablePrefix+`deployment_doc logs ON logs.family='dp_appmodel_tasklog_t'
  AND logs.payload->>'taskId'=task.id
WHERE parent.family='dp_appmodel_job_t' AND parent.id=$1 AND parent.payload->>'status'='success'
  AND parent.payload#>>'{taskList,0,taskId}'=child.id
  AND child.payload#>>'{taskList,0,taskId}'=task.id
  AND parent.payload->>'appId'='owner'`, job).Scan(&childID, &childStatus, &taskID, &taskStatus, &detail); err != nil {
		t.Fatal(err)
	}
	if childID == "" || taskID == "" || childStatus != "success" || taskStatus != "success" || detail != "发送启动命令" {
		t.Fatal(childID, childStatus, taskID, taskStatus, detail)
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND id IN ($2,$3) AND payload->>'deployNum'='1'`, contract.ModelFamily, base, cluster).Scan(&count); err != nil || count != 2 {
		t.Fatal(count, err)
	}

	unsupported := call("POST", contract.Prefix+"/save", "owner", `{"amName":"外部步骤","amVersion":"1","amType":"app","share":"N","steps":[{"stepType":"script","stepName":"示例","execUser":"ops","script":"echo fixture"}]}`, "200").String("data")
	call("POST", contract.DeployPrefix+"/deployApp", "owner", fmt.Sprintf(`{"amId":%q,"jobName":"外部步骤","regions":"global","timeOut":10}`, unsupported), "201")
	if err := db.QueryRow(`SELECT count(*) FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND payload->>'amId'=$2`, contract.ModelJobFamily, unsupported).Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}

	call("POST", contract.DeployPrefix+"/deleteJobs", "owner", fmt.Sprintf(`{"jobIds":[%q]}`, job), "200")
	if err := db.QueryRow(`SELECT count(*) FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family IN ($1,$2,$3)`, contract.ModelJobFamily, contract.TaskFamily, contract.TaskLogFamily).Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
}
