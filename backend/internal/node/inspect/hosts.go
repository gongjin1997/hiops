package inspect

import (
	"context"
	"database/sql"
	"net/http"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/agentproto"
	"hiops/internal/cmdb/hostref"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

type host struct {
	Finding
	status string
}

type assetCursor struct{ ID, Check string }

func (i inspection) cursor(id string) string {
	return httpx.EncodeCursor(assetCursor{id, store.TokenDigest(strings.Join([]string{i.key, "assets", id}, "\x00"))})
}

func (i inspection) candidates(ctx context.Context, out map[string]any) error {
	var c assetCursor
	if i.Cursor != "" && (httpx.DecodeCursor(i.Cursor, &c) != nil || c.ID == "" || strings.ContainsRune(c.ID, 0) || i.cursor(c.ID) != i.Cursor) {
		return badCursor
	}
	limit := 200
	if i.Limit != nil {
		limit = *i.Limit
	}
	hosts, total, err := i.hosts(ctx, c.ID, limit+1, nil)
	if err != nil {
		return err
	}
	if len(hosts) > limit {
		out["nextCursor"] = i.cursor(hosts[limit-1].Asset)
		hosts = hosts[:limit]
	}
	items := make([]Finding, len(hosts))
	for j, h := range hosts {
		items[j] = h.Finding
	}
	out["items"], out["total"] = items, total
	return nil
}

// hosts 按编号顺序读出在用的主机和它们的节点。ids 不为空时只要这些，不数总数。
func (i inspection) hosts(ctx context.Context, after string, limit int, ids []string) (hosts []*host, total int, err error) {
	if ids == nil {
		if err = i.db.QueryRowContext(ctx, "SELECT count(*) FROM cmdb_hosts h WHERE "+hostref.InUse("h")).Scan(&total); err != nil {
			return nil, 0, err
		}
	}
	hosts, err = store.Rows(ctx, i.db, func(row *sql.Rows, h **host) error {
		*h = &host{}
		err := row.Scan(&(*h).Asset, &(*h).Name, &(*h).IP, &(*h).Node, &(*h).status)
		(*h).Binding = store.TokenDigest(i.key + "\x00" + httpx.EncodeCursor((*h).Finding))
		return err
	}, `SELECT h.id,h.name,h.address,coalesce(n.id,''),CASE WHEN n.id IS NULL THEN 'unregistered' WHEN n.disabled_at IS NOT NULL THEN 'disabled'
 WHEN n.last_seen>=statement_timestamp()-`+agentproto.OnlineWindowSQL+` THEN 'ok' ELSE 'timeout' END
 FROM cmdb_hosts h LEFT JOIN node_agents n ON n.environment_id=$1 AND n.host_asset_id=h.id AND n.retired_at IS NULL
 WHERE `+hostref.InUse("h")+` AND h.id>$2 AND ($4::text[] IS NULL OR h.id=ANY($4)) ORDER BY h.id LIMIT $3`, i.env, after, limit, pq.Array(ids))
	return hosts, total, err
}

// resolve 核对整批主机还是选择时的那些。下发文件核对前、返回结果前各核对一次。
func (i inspection) resolve(r *http.Request) ([]*host, error) {
	if err := i.authorize(r); err != nil {
		return nil, err
	}
	db, app, err := i.OpenEnvDB(r.Context(), i.env)
	if err != nil {
		return nil, err
	}
	if db != i.db || app != i.app {
		return nil, changed
	}
	ids := make([]string, len(i.Targets))
	for j, t := range i.Targets {
		ids[j] = t.AssetID
	}
	found, _, err := i.hosts(r.Context(), "", len(ids), ids)
	if err != nil {
		return nil, err
	}
	indexed := map[string]*host{}
	for _, h := range found {
		indexed[h.Asset] = h
	}
	hosts := make([]*host, len(i.Targets))
	for j, t := range i.Targets {
		h := indexed[t.AssetID]
		if h == nil {
			return nil, denied
		}
		if h.Binding != t.Binding {
			return nil, changed
		}
		hosts[j] = h
	}
	return hosts, nil
}

func (i inspection) check(r *http.Request, out map[string]any) error {
	hosts, err := i.resolve(r)
	if err != nil {
		return err
	}
	var answers map[string]agentproto.ServiceCheckResult
	asked := map[string]bool{}
	if i.File != nil {
		var nodes []string
		for _, h := range hosts {
			if h.status == "ok" {
				nodes, asked[h.Node] = append(nodes, h.Node), true
			}
		}
		if len(nodes) > 0 {
			ctx, cancel := context.WithDeadline(r.Context(), i.now.Add(maxFileWait))
			defer cancel()
			if answers, err = i.CheckFiles(ctx, i.db, i.env, i.app, nodes, i.File.Path, strings.ToLower(strings.TrimPrefix(i.File.Digest, "sha256:"))); err != nil {
				return err
			}
			if hosts, err = i.resolve(r); err != nil {
				return err
			}
		}
	}
	items := make([]Finding, len(hosts))
	for j, h := range hosts {
		items[j] = h.Finding
		items[j].Status, items[j].FileStatus = h.status, "unchecked"
		if h.status == "ok" && asked[h.Node] {
			answer, answered := answers[h.Node]
			items[j].FileStatus, items[j].Reason = conclusion(answer, answered)
		}
	}
	out["items"], out["total"] = items, len(items)
	return nil
}

func conclusion(answer agentproto.ServiceCheckResult, answered bool) (status, reason string) {
	switch {
	case !answered:
		return "unchecked", "节点没有在时限内完成核对，请稍后复查"
	case answer.FileState != "":
		return answer.FileState, ""
	case answer.Message == "":
		return "unchecked", "节点没有给出核对结论，请复查"
	default:
		return "unchecked", answer.Message
	}
}
