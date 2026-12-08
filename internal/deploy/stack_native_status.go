package deploy

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/store"
)

const StackStatusDeployPath = StackPrefix + "/deployStack"
const stackStatusExecutor = "go-stack-status"

type StackStatusRequest struct {
	ID, App, Actor, Stack, Host, Address, Port, Rule string
	PendingID                                        string
}

type StackStatusBackend struct {
	Queue func(context.Context, *sql.Tx, StackStatusRequest) error
	State func(context.Context, *sql.Tx, string, string) (string, error)
}

func IsStackStatusRejection(err error) bool {
	var rejected modelError
	return errors.As(err, &rejected)
}

func stackStatusCommand(stack, command document) bool {
	o := modelStackOrigin{App: stack.string("appId"), Actor: stack.string("createBy"), Job: stack.string("modelJobId"),
		Task: stack.string("modelTaskId"), Model: stack.string("appModelId")}
	hostLog, group := stack.string("modelHostLogId"), stack.string("modelGroupId")
	return o.owns(stack) && hostLog != "" && group == o.groupID() &&
		stack.string("stackId") == resourceNetworkID("model-stack-host-v1", group, hostLog)[:32] &&
		command.string("name") == catalogStatusName && command.string("type") == "script" &&
		command["script"] == "" && command.string("builtin") == catalogStatusBuiltin
}

// ReadStackStatusTarget is also used at node handoff. The queue's identity
// must still name this exact catalog operation and its unchanged selector.
func ReadStackStatusTarget(ctx context.Context, tx *sql.Tx, app, id string) (StackStatusRequest, error) {
	stack, err := findDocument(ctx, tx, stackDataFamily, id, "stackId", app, false)
	if err != nil {
		return StackStatusRequest{}, err
	}
	command, err := selectStackCommand(stack, catalogStatusName)
	if err != nil || !stackStatusCommand(stack, command) {
		return StackStatusRequest{}, modelError("堆栈缺少本地内置检查")
	}
	port, err := strconv.Atoi(stack.string("port"))
	if err != nil || port < 1 || port > 65535 {
		return StackStatusRequest{}, modelError("堆栈端口无效")
	}
	return StackStatusRequest{App: app, Stack: id, Host: stack.string("hostName"), Address: stack.string("hostIp"),
		Port: strconv.Itoa(port), Rule: stack.string("processRule"), PendingID: stack.string("stackStatusPendingId")}, nil
}

func invalidateChangedStackStatus(stack, next document) {
	for _, field := range []string{"hostName", "hostIp", "port", "processRule"} {
		if stack.string(field) != next.string(field) {
			delete(stack, "stackStatusPendingId")
			delete(stack, "stackStatusPrevious")
			delete(stack, "serviceStatus")
			stack["runningStatus"] = "create"
			return
		}
	}
	if stack.string("groupId") != next.string("groupId") && stack.string("stackStatusPendingId") != "" {
		stack["runningStatus"] = stack.string("stackStatusPrevious")
		delete(stack, "stackStatusPendingId")
		delete(stack, "stackStatusPrevious")
	}
}

func (s service) deployStackStatus(r *http.Request, app, actor, stack string) (reply, error) {
	if s.stackStatus.Queue == nil {
		return reply{}, modelError("当前环境未登记原生堆栈状态检查")
	}
	ctx := r.Context()
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	request, err := ReadStackStatusTarget(ctx, tx, app, stack)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return reply{}, modelError("运维堆栈不存在或不可访问")
		}
		return reply{}, err
	}
	busy, err := stackConfigPending(ctx, tx, app, stack)
	if err != nil {
		return reply{}, err
	}
	if busy {
		return reply{}, modelError("当前堆栈配置仍在等待节点回执")
	}
	request.ID, request.Actor = uuid(), actor
	if err := s.stackStatus.Queue(ctx, tx, request); err != nil {
		var rejected IACScriptRejection
		if errors.As(err, &rejected) {
			return reply{}, modelError(rejected.Error())
		}
		return reply{}, err
	}
	now := time.Now().Format(timeFormat)
	log := document{"logId": request.ID, "stackId": stack, "appId": app, "createBy": actor, "createDate": now,
		"hostName": request.Host, "hostIp": request.Address, "port": request.Port, "exeType": catalogStatusName,
		"status": "running", "pluginType": "go", "executor": stackStatusExecutor, "execResult": []document{}}
	addStackScriptLog(log, "start", "等待本地节点状态回执")
	if err := saveDocument(ctx, tx, stackLogFamily, request.ID, log); err != nil {
		return reply{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE `+store.LegacyTablePrefix+`deployment_doc SET payload=payload||jsonb_build_object(
 'runningStatus','running','stackStatusPendingId',$4::text,
 'stackStatusPrevious',coalesce(payload->>'stackStatusPrevious',payload->>'runningStatus','create'))
 WHERE family=$1 AND id=$2 AND payload->>'appId'=$3`,
		stackDataFamily, stack, app, request.ID); err != nil {
		return reply{}, err
	}
	if err := tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "stack.status", request.ID)
	return reply{Code: "200", Fields: document{"jobId": request.ID}}, nil
}

func (s service) refreshStackStatus(ctx context.Context, app, stack, id string) error {
	if s.stackStatus.State == nil {
		return nil
	}
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var key string
	err = tx.QueryRowContext(ctx, `SELECT id FROM `+store.LegacyTablePrefix+`deployment_doc
WHERE family=$1 AND payload->>'appId'=$2 AND payload->>'stackId'=$3 AND ($4='' OR id=$4)
 AND payload->>'executor'=$5 AND payload->>'status'='running' ORDER BY seq LIMIT 1`,
		stackLogFamily, app, stack, id, stackStatusExecutor).Scan(&key)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	state, err := s.stackStatus.State(ctx, tx, key, app)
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
	row, err := findDocument(ctx, tx, stackLogFamily, id, "logId", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil || row.string("executor") != stackStatusExecutor || row.string("status") != "running" {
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
	row["endDate"] = time.Now().Format(timeFormat)
	addStackScriptLog(row, "checkJid", msg)
	if err := saveDocument(ctx, tx, stackLogFamily, id, row); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE `+store.LegacyTablePrefix+`deployment_doc member
 SET payload=(member.payload-'stackStatusPendingId'-'stackStatusPrevious')||
 CASE WHEN $4 THEN jsonb_build_object('runningStatus',$5::text,'serviceStatus',$6::text)
 ELSE jsonb_build_object('runningStatus',coalesce(member.payload->>'stackStatusPrevious','create')) END
 WHERE member.family=$1 AND member.id=$2 AND member.payload->>'appId'=$3
 AND member.payload->>'stackStatusPendingId'=$7`,
		stackDataFamily, row.string("stackId"), app, observed && !timedOut, row.string("status"), state, id)
	return err
}
