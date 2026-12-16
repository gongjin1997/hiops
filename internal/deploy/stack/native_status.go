package stack

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/deploy/contract"
)

const stackStatusExecutor = "go-stack-status"

func IsStackStatusRejection(err error) bool {
	var rejected contract.ModelError
	return errors.As(err, &rejected)
}

func stackStatusCommand(stack, command contract.Document) bool {
	o := ModelStackOrigin{App: stack.String("appId"), Actor: stack.String("createBy"), Job: stack.String("modelJobId"),
		Task: stack.String("modelTaskId"), Model: stack.String("appModelId")}
	hostLog, group := stack.String("modelHostLogId"), stack.String("modelGroupId")
	return o.owns(stack) && hostLog != "" && group == o.groupID() &&
		stack.String("stackId") == contract.ResourceNetworkID("model-stack-host-v1", group, hostLog)[:32] &&
		command.String("name") == CatalogStatusName && command.String("type") == "script" &&
		command["script"] == "" && command.String("builtin") == CatalogStatusBuiltin
}

// ReadStackStatusTarget is also used at node handoff. The queue's identity
// must still name this exact catalog operation and its unchanged selector.
func ReadStackStatusTarget(ctx context.Context, tx *sql.Tx, app, id string) (contract.StackStatusRequest, error) {
	stack, err := contract.FindDocument(ctx, tx, contract.StackDataFamily, id, "stackId", app, false)
	if err != nil {
		return contract.StackStatusRequest{}, err
	}
	command, err := selectStackCommand(stack, CatalogStatusName)
	if err != nil || !stackStatusCommand(stack, command) {
		return contract.StackStatusRequest{}, contract.ModelError("堆栈缺少本地内置检查")
	}
	port, err := strconv.Atoi(stack.String("port"))
	if err != nil || port < 1 || port > 65535 {
		return contract.StackStatusRequest{}, contract.ModelError("堆栈端口无效")
	}
	return contract.StackStatusRequest{App: app, Stack: id, Host: stack.String("hostName"), Address: stack.String("hostIp"),
		Port: strconv.Itoa(port), Rule: stack.String("processRule"), PendingID: stack.String("stackStatusPendingId")}, nil
}

func invalidateChangedStackStatus(stack, next contract.Document) {
	for _, field := range []string{"hostName", "hostIp", "port", "processRule"} {
		if stack.String(field) != next.String(field) {
			delete(stack, "stackStatusPendingId")
			delete(stack, "stackStatusPrevious")
			delete(stack, "serviceStatus")
			stack["runningStatus"] = "create"
			return
		}
	}
	if stack.String("groupId") != next.String("groupId") && stack.String("stackStatusPendingId") != "" {
		stack["runningStatus"] = stack.String("stackStatusPrevious")
		delete(stack, "stackStatusPendingId")
		delete(stack, "stackStatusPrevious")
	}
}

func (s Service) deployStackStatus(r *http.Request, app, actor, stack string, scope CheckScope) (contract.Reply, error) {
	if s.StackStatus.Queue == nil {
		return contract.Reply{}, contract.ModelError("当前环境未登记原生堆栈状态检查")
	}
	ctx := r.Context()
	tx, err := s.LockWrites(ctx)
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()
	if err = scope.Authorize(ctx, tx, true); err != nil {
		return contract.Reply{}, contract.ModelError("请核对环境确认和检查权限")
	}
	// A check set saved while this request was waiting must not be
	// bypassed through the native fallback.
	_, cfg, err := ResolveStackOpsForStackTx(ctx, tx, app, stack)
	if err != nil || len(cfg.StatusChecks) != 0 {
		return contract.Reply{}, contract.ModelError("堆栈检查配置或归属已变更")
	}
	request, err := ReadStackStatusTarget(ctx, tx, app, stack)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return contract.Reply{}, contract.ModelError("运维堆栈不存在或不可访问")
		}
		return contract.Reply{}, err
	}
	busy, err := stackConfigPending(ctx, tx, app, stack)
	if err != nil {
		return contract.Reply{}, err
	}
	if busy {
		return contract.Reply{}, contract.ModelError("当前堆栈配置仍在等待节点回执")
	}
	request.ID, request.Actor = contract.UUID(), actor
	if err := s.StackStatus.Queue(ctx, tx, request); err != nil {
		var rejected contract.IACScriptRejection
		if errors.As(err, &rejected) {
			return contract.Reply{}, contract.ModelError(rejected.Error())
		}
		return contract.Reply{}, err
	}
	now := time.Now().Format(contract.TimeFormat)
	log := contract.Document{"logId": request.ID, "stackId": stack, "appId": app, "createBy": actor, "createDate": now,
		"hostName": request.Host, "hostIp": request.Address, "port": request.Port, "exeType": CatalogStatusName,
		"status": "running", "pluginType": "go", "executor": stackStatusExecutor, "execResult": []contract.Document{}}
	addStackScriptLog(log, "start", "等待本地节点状态回执")
	if err := contract.SaveDocument(ctx, tx, contract.StackLogFamily, request.ID, log); err != nil {
		return contract.Reply{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE deploy_stack_entries SET payload=payload||jsonb_build_object(
 'runningStatus','running','stackStatusPendingId',$3::text,
 'stackStatusPrevious',coalesce(payload->>'stackStatusPrevious',payload->>'runningStatus','create'))
 WHERE id=$1 AND payload->>'appId'=$2`,
		stack, app, request.ID); err != nil {
		return contract.Reply{}, err
	}
	if err := tx.Commit(); err != nil {
		return contract.Reply{}, err
	}
	s.Record(r, "stack.status", request.ID)
	return contract.Reply{Code: "200", Fields: contract.Document{"jobId": request.ID}}, nil
}

func (s Service) refreshStackStatus(ctx context.Context, app, stack, id string) error {
	if s.StackStatus.State == nil {
		return nil
	}
	tx, err := s.LockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var key string
	err = tx.QueryRowContext(ctx, `SELECT id FROM deploy_stack_logs
WHERE family=$1 AND payload->>'appId'=$2 AND payload->>'stackId'=$3 AND ($4='' OR id=$4)
 AND payload->>'executor'=$5 AND payload->>'status'='running' ORDER BY seq LIMIT 1`,
		contract.StackLogFamily, app, stack, id, stackStatusExecutor).Scan(&key)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	state, err := s.StackStatus.State(ctx, tx, key, app)
	if err != nil || state == "" {
		return err
	}
	// An authoritative observation is published by the receipt transaction.
	// This fallback only closes a missing or expired observation as unknown.
	if err := PublishStackStatus(ctx, tx, app, key, agentproto.StackUnknown, state == "timeout", false); err != nil {
		return err
	}
	return tx.Commit()
}

// PublishStackStatus runs with the same app-model transaction lock as stack
// edits, deletion, and admission. Only the latest requested probe may update
// its member. An authoritative unknown is distinct from a missing or
// unauthorized observation, which retains the last observed service state.
func PublishStackStatus(ctx context.Context, tx *sql.Tx, app, id, state string, timedOut, observed bool) error {
	row, err := contract.FindDocument(ctx, tx, contract.StackLogFamily, id, "logId", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil || row.String("executor") != stackStatusExecutor || row.String("status") != "running" {
		return err
	}
	row["serviceStatus"] = state
	msg := "服务状态不可确认"
	row["status"] = "fail"
	switch state {
	case agentproto.StackRunning:
		row["status"], msg = "success", "服务正在运行"
	case agentproto.StackStopped:
		msg = "服务已停止"
	}
	if timedOut {
		row["status"], msg = "timeout", "本次状态检查未在时限内确认"
	}
	row["endDate"] = time.Now().Format(contract.TimeFormat)
	addStackScriptLog(row, "checkJid", msg)
	if err := contract.SaveDocument(ctx, tx, contract.StackLogFamily, id, row); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE deploy_stack_entries member
 SET payload=(member.payload-'stackStatusPendingId'-'stackStatusPrevious')||
 CASE WHEN $3 THEN jsonb_build_object('runningStatus',$4::text,'serviceStatus',$5::text)
 ELSE jsonb_build_object('runningStatus',coalesce(member.payload->>'stackStatusPrevious','create')) END
 WHERE member.id=$1 AND member.payload->>'appId'=$2
 AND member.payload->>'stackStatusPendingId'=$6`,
		row.String("stackId"), app, observed && !timedOut, row.String("status"), state, id)
	return err
}
