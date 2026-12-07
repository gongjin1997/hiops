package legacyappmodel

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
)

type IACNode struct{ Address, Binding string }
type IACAgentBatch struct {
	ID, Environment, App, Actor string
	Timeout                     int
	Hosts                       []string
	Nodes                       map[string]IACNode
}
type IACFileHandoff struct {
	IACAgentBatch
	Target, User, SHA256 string
	Mode                 uint32
}
type IACAgentOperations struct {
	Authorize       func(context.Context, *sql.Tx, string) (bool, error)
	Files           IACFileRegistry
	ModelFiles      ModelFileTransport
	ModelScripts    ModelScriptTransport
	SendAPIRules    SendAPIRegistry
	Scripts         IACScriptRegistry
	Nodes           func(context.Context, *sql.Tx, string, string, string, []string) (map[string]IACNode, error)
	SaltNodes       func(context.Context, *sql.Tx, string, string, string, []string) (map[string]IACNode, error)
	QueueFile       func(*http.Request, *sql.Tx, IACFileHandoff) (map[string]string, error)
	QueueSaltFile   func(*http.Request, *sql.Tx, IACFileHandoff) (map[string]string, error)
	QueueScript     func(*http.Request, *sql.Tx, IACScriptHandoff) (map[string]string, error)
	QueueSaltScript func(*http.Request, *sql.Tx, IACScriptHandoff) (map[string]string, error)
	Observe         func(*http.Request, []string, string) (map[string]string, error)
}

func readIACComponentTimeout(in document) (int, error) {
	if in["timeout"] == nil {
		return 1500, nil
	}
	seconds, err := strconv.Atoi(in.string("timeout"))
	if err != nil || seconds < 1 || seconds > 604800 {
		return 0, modelError("IaC 超时时间无效")
	}
	return seconds, nil
}

func (s service) refreshIACAgentJob(ctx context.Context, env, app, id string) error {
	// Historical and other component records do not have a native transport job.
	var raw []byte
	err := s.db.QueryRowContext(ctx, "SELECT payload FROM liveops_deployment_doc WHERE family=$1 AND id=$2 AND payload->>'appid'=$3 AND payload->>'project'=$4 AND payload->>'executor' IN ($5,$6) AND payload->>'status'='running'", iacJobFamily, id, app, env, IACFileExecutor, NativeIACScriptExecutor).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	job, err := decodeDocument(raw)
	if err != nil {
		return err
	}
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	kind := "sendfile"
	if job.string("executor") == NativeIACScriptExecutor {
		kind = "runscript"
	}
	rows, err := tx.QueryContext(ctx, `SELECT d.payload,t.status,t.receipt,j.deadline<=clock_timestamp(),t.finished_at>=j.deadline
 FROM liveops_deployment_doc d JOIN liveops_basic_targets t ON t.id=d.payload->>'jid' AND t.job=$1 AND t.node_name=d.payload->>'host'
 JOIN liveops_basic_jobs j ON j.job=t.job AND j.kind=$6 AND j.requester=$5
 WHERE d.family=$2 AND d.payload->>'parentJobId'=$1 AND d.payload->>'appid'=$3 AND d.payload->>'project'=$4 AND d.payload->>'status' IN ('queued','running')
 ORDER BY d.seq`, id, iacSubJobFamily, app, env, job.string("createdBy"), kind)
	if err != nil {
		return err
	}
	var updates []document
	for rows.Next() {
		var data, receipt []byte
		var state string
		var expired bool
		var late sql.NullBool
		if err = rows.Scan(&data, &state, &receipt, &expired, &late); err != nil {
			rows.Close()
			return err
		}
		sub, err := decodeDocument(data)
		if err != nil {
			rows.Close()
			return err
		}
		switch state {
		case "success":
			if kind == "sendfile" {
				refreshIACFile(job, sub, receipt)
			} else {
				observeNativeIACScript(job, sub, receipt, true)
			}
			sub["phase"] = "end"
		case "fail", "canceled":
			sub["status"], sub["phase"] = "fail", "end"
			if late.Bool {
				sub["status"] = "timeout"
			}
			if kind == "runscript" && !late.Bool {
				observeNativeIACScript(job, sub, receipt, false)
				break
			}
			msg := "分发失败，节点未确认文件落地"
			if kind == "runscript" {
				msg = "节点脚本任务未完成"
			}
			if res, e := decodeDocument(receipt); e == nil && res.string("message") != "" {
				msg = res.string("message")
			}
			setIACLog(sub, "end", msg)
		default:
			if expired {
				sub["status"] = "timeout"
				sub["phase"] = "end"
				setIACLog(sub, "timeout", "等待节点回执超时")
			} else if state == "running" && sub.string("status") == "queued" {
				sub["status"] = "running"
				message := "已登记节点领取了文件"
				if kind == "runscript" {
					message = "已登记节点领取了脚本任务"
				}
				setIACLog(sub, "calling", message)
			} else {
				continue
			}
		}
		updates = append(updates, sub)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if len(updates) == 0 {
		return nil
	}
	for _, sub := range updates {
		if err = saveDocument(ctx, tx, iacSubJobFamily, sub.string("id"), sub); err != nil {
			return err
		}
	}
	return aggregateIACJob(ctx, tx, app, id)
}
