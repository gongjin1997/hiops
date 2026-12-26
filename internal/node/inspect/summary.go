package inspect

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"hiops/internal/cmdb/hostref"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

const summaryPage = 200

type summaryCursor struct{ Name, Node, Check string }

func (i inspection) continuation(c summaryCursor) string {
	c.Check = ""
	c.Check = store.TokenDigest(i.key + "|summary|" + httpx.EncodeCursor(c))
	return httpx.EncodeCursor(c)
}

// summary 是节点心跳的一次快照，按节点名称分页。
func (i inspection) summary(ctx context.Context, out map[string]any) error {
	var c summaryCursor
	if i.Cursor != "" && (httpx.DecodeCursor(i.Cursor, &c) != nil || c.Node == "" || i.continuation(c) != i.Cursor) {
		return badCursor
	}
	tx, err := i.ControlDB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var total, online, active int
	var observedAt time.Time
	if err = tx.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER (WHERE `+hostref.NodeOnline("n")+`),statement_timestamp()
 FROM node_agents n WHERE project_id=$1`, i.env).Scan(&total, &online, &observedAt); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,name,coalesce(address,''),coalesce(environment,''),last_seen,
 disabled_at IS NOT NULL,token_hash<>'',`+hostref.NodeRetired("n")+`,`+hostref.AgentRespondingAt("n", "$5::timestamptz")+`
 FROM node_agents n WHERE project_id=$1 AND ($3='' OR (name,id)>($2,$3)) ORDER BY name,id LIMIT $4`, i.env, c.Name, c.Node, summaryPage+1, observedAt)
	if err != nil {
		return err
	}
	defer rows.Close()
	nodes := []map[string]any{}
	for rows.Next() {
		if len(nodes) == summaryPage {
			out["nextCursor"] = i.continuation(c)
			break
		}
		var addr, env string
		var seen sql.NullTime
		var disabled, registered, retired, responding bool
		if err = rows.Scan(&c.Node, &c.Name, &addr, &env, &seen, &disabled, &registered, &retired, &responding); err != nil {
			return err
		}
		status, detail := "offline", "心跳超时或未上报"
		switch {
		case retired:
			status, detail = "retired", "节点已退服"
		case disabled:
			status, detail = "disabled", "节点已停用"
		case !registered:
			detail = "节点尚未完成接入"
		case responding:
			status, detail = "online", fmt.Sprintf("hiops-agent 心跳正常（%s）", seen.Time.UTC().Format(time.RFC3339))
			active++
		}
		nodes = append(nodes, map[string]any{"nodeId": c.Node, "name": c.Name, "address": addr, "targetEnvironment": env, "status": status, "detail": detail})
	}
	if err = rows.Close(); err != nil {
		return err
	}
	if err = rows.Err(); err != nil {
		return err
	}
	out["nodeTotal"], out["onlineTotal"] = total, online
	out["totalNodes"], out["onlineNodes"], out["nodeFindings"] = len(nodes), active, nodes
	return tx.Commit()
}
