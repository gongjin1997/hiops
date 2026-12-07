package legacyappmodel

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"time"
)

// ResourceAgentWorkID binds node polling to one original deployment task and check.
func ResourceAgentWorkID(environment string, in ResourceAgentWork) string {
	binding := strings.Join([]string{environment, in.AppID, in.OrderID, in.TaskID, in.InstanceID, in.Action, strconv.Itoa(in.Attempt)}, "\x00")
	digest := sha256.Sum256([]byte(binding))
	return "appdeploy-" + hex.EncodeToString(digest[:])
}

func (s service) verifyECSNodeReceipts(ctx context.Context, tx *sql.Tx, call deploymentStepCall, nodes []resourceAgentNode) (bool, error) {
	const query = `SELECT n.id FROM nodes n JOIN relay_node_lifecycle w ON w.node_id=n.id
 WHERE w.id=$1 AND w.project_id=$2 AND w.application=$3 AND w.actor=$4 AND w.node_id=$5
 AND w.action='status' AND w.status='succeeded' AND w.observed_state='active'
 AND n.project_id=w.project_id AND n.environment=w.environment AND n.disabled_at IS NULL
 AND n.name=w.target_name AND n.name=$6 AND n.address=w.target_address AND n.address=$7
 AND n.token_hash=w.target_token_hash AND n.token_hash<>'' FOR SHARE OF n,w`
	for _, n := range nodes {
		want := ResourceAgentWorkID(s.parameterEnvironment, ResourceAgentWork{AppID: call.app, OrderID: call.job, TaskID: call.task, InstanceID: n.Instance, Action: "status", Attempt: n.Check})
		if want != n.Work {
			return false, nil
		}
		var id string
		err := tx.QueryRowContext(ctx, query, n.Work, s.parameterEnvironment, call.app, call.actor, n.Node, n.Host, n.Address).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
	return len(nodes) > 0, nil
}

func (s service) recordECSTargetLogs(ctx context.Context, tx *sql.Tx, call deploymentStepCall, step admittedStackStep, now time.Time) error {
	stamp := now.Format(timeFormat)
	for i, h := range step.ECSHosts {
		phase, state, message := "waitingNodes", "running", "云主机已生成，等待本环境节点确认"
		if i < len(step.ECSNodes) {
			n := step.ECSNodes[i]
			switch n.Phase {
			case "ready":
				phase, state, message = "ready", "success", "已核实节点服务状态"
			case "fail":
				phase, state, message = "failed", "fail", "节点身份或服务状态核验失败"
			default:
				if n.Status != "" {
					phase = n.Status
				}
			}
		}
		if (step.Result == "fail" || step.Result == "timeout") && state != "success" {
			state, phase, message = step.Result, step.Result, "原作业已结束，节点未通过核验"
		}
		id := resourceNetworkID("ecs-host-log-v1", call.app, call.job, call.task, h.ID)
		log, err := findDocument(ctx, tx, taskLogFamily, id, "logId", call.app, false)
		if errors.Is(err, sql.ErrNoRows) {
			log = document{"logId": id, "appId": call.app, "jobId": call.job, "taskId": call.task, "taskType": ecsStepType, "hostName": h.Name, "hostIp": h.IP, "ecsNodeLog": true, "startDate": stamp}
		} else if err != nil {
			return err
		}
		if log.string("ecsPhase") == phase && log.string("status") == state {
			continue
		}
		entries := log.objects("execResult")
		entries = append(entries, document{"time": stamp, "status": state, "logType": phase, "message": message, "msg": message})
		log["execResult"], log["ecsPhase"], log["status"] = entries, phase, state
		if terminalJob(state) {
			log["endDate"] = stamp
		}
		if err = saveDocument(ctx, tx, taskLogFamily, id, log); err != nil {
			return err
		}
	}
	return nil
}
