package saltapi

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

// The two original lists have independent ends. An exhausted list must
// remain empty while the other one is still being paged.
type summaryCursor struct {
	Name, Node             string
	Master                 int64
	NodesDone, MastersDone bool
	Check                  string
}

func (i inspection) continuation(c summaryCursor) string {
	c.Check = ""
	c.Check = store.TokenDigest(i.key + "|summary|" + httpx.EncodeCursor(c))
	return httpx.EncodeCursor(c)
}

func (i inspection) summary(ctx context.Context, out map[string]any) error {
	var c summaryCursor
	if i.Cursor != "" && (httpx.DecodeCursor(i.Cursor, &c) != nil || i.continuation(c) != i.Cursor || c.NodesDone && c.MastersDone) {
		return badCursor
	}
	if err := i.nodes(ctx, out, &c); err != nil {
		return err
	}
	if err := i.masters(ctx, out, &c); err != nil {
		return err
	}
	if !c.NodesDone || !c.MastersDone {
		out["nextCursor"] = i.continuation(c)
	}
	return nil
}

func (i inspection) nodes(ctx context.Context, out map[string]any, c *summaryCursor) error {
	tx, err := i.ControlDB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var total, online, active int
	var observed time.Time
	if err = tx.QueryRowContext(ctx, `SELECT statement_timestamp(), count(*),count(*) FILTER (WHERE disabled_at IS NULL AND retired_at IS NULL
 AND last_seen BETWEEN statement_timestamp() - `+agentproto.OnlineWindowSQL+` AND statement_timestamp())
 FROM node_agents WHERE project_id=$1`, i.env).Scan(&observed, &total, &online); err != nil {
		return err
	}
	nodes := []map[string]any{}
	if !c.NodesDone {
		rows, err := tx.QueryContext(ctx, `SELECT id,name,coalesce(address,''),coalesce(environment,''),last_seen,disabled_at,retired_at
 FROM node_agents WHERE project_id=$1 AND ($3='' OR (name,id)>($2,$3)) ORDER BY name,id LIMIT 201`, i.env, c.Name, c.Node)
		if err != nil {
			return err
		}
		defer rows.Close()
		c.NodesDone = true
		for rows.Next() {
			if len(nodes) == 200 {
				c.NodesDone = false
				break
			}
			var addr, env string
			var seen, disabled, retired sql.NullTime
			if err = rows.Scan(&c.Node, &c.Name, &addr, &env, &seen, &disabled, &retired); err != nil {
				return err
			}
			status, detail := "offline", "心跳超时或未上报"
			switch {
			case retired.Valid:
				status, detail = "retired", "节点已退服"
			case disabled.Valid:
				status, detail = "disabled", "节点已停用"
			case recent(observed, seen):
				status, detail = "online", fmt.Sprintf("Go Agent 心跳正常（%s）", seen.Time.UTC().Format(time.RFC3339))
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
	}
	out["nodeTotal"], out["onlineTotal"] = total, online
	out["totalNodes"], out["onlineNodes"], out["nodeFindings"] = len(nodes), active, nodes
	return tx.Commit()
}
func recent(now time.Time, seen sql.NullTime) bool {
	return seen.Valid && !seen.Time.After(now) && now.Sub(seen.Time) <= agentproto.OnlineWindow
}

func (i inspection) masters(ctx context.Context, out map[string]any, c *summaryCursor) error {
	tx, err := i.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var total, bindings, files int
	if err = tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM node_salt_masters),
 (SELECT count(*) FROM node_salt_minion_bindings WHERE app_id=$1),
 (SELECT count(*) FROM node_salt_file_rules WHERE app_id=$1)`, i.app).Scan(&total, &bindings, &files); err != nil {
		return err
	}
	masters := []map[string]any{}
	if !c.MastersDone {
		rows, err := tx.QueryContext(ctx, `SELECT id,endpoint,host(address),state,running FROM node_salt_masters WHERE id>$1 ORDER BY id LIMIT 101`, c.Master)
		if err != nil {
			return err
		}
		defer rows.Close()
		c.MastersDone = true
		for rows.Next() {
			if len(masters) == 100 {
				c.MastersDone = false
				break
			}
			var ep, addr, st, run string
			if err = rows.Scan(&c.Master, &ep, &addr, &st, &run); err != nil {
				return err
			}
			if u, e := url.Parse(ep); e != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
				ep = ""
			}
			masters = append(masters, map[string]any{"id": c.Master, "endpoint": ep, "address": addr, "status": st, "running": run})
		}
		if err = rows.Close(); err != nil {
			return err
		}
		if err = rows.Err(); err != nil {
			return err
		}
	}
	out["masterTotal"], out["saltBindings"], out["managedFiles"] = total, bindings, files
	out["saltMasters"], out["masterFindings"] = len(masters), masters
	return tx.Commit()
}
