// Package inspect 是节点巡检：逐台看主机有没有接入、hiops-agent 在不在线，还能让主机核对自己的一个文件。
// 只读：不改主机上的任何东西，也不回传文件内容，节点只回一致、不一致或不存在。
package inspect

import (
	"cmp"
	"context"
	"database/sql"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/agentproto"
	"hiops/internal/cmdb/hostref"
	"hiops/internal/envapi"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

// maxHosts 是一批最多几台主机。fileWait 是等节点核对文件的最长时间，没赶上的按“未核对”返回。
const (
	maxHosts = 32
	fileWait = 18 * time.Second
)

// FileChecker 让这些节点各自核对同一个文件，返回节点编号到结论。时限内没应答的节点不在结果里。
type FileChecker func(ctx context.Context, db *sql.DB, env string, nodes []string, path, sha256 string) (map[string]agentproto.ServiceCheckResult, error)

type API struct {
	envapi.API
	CheckFiles FileChecker
}

func (a API) Register(m *http.ServeMux) {
	a.Handle(m, http.MethodPost, "/nodes/inspect", perm.PermNodeInspectExecute, "巡检主机的接入状态和文件", a.inspect, InspectRequest{}, Inspection{})
}

type InspectRequest struct {
	HostIDs []string     `json:"hostIds" label:"主机编号" required:"true" desc:"1 至 32 台"`
	File    *InspectFile `json:"file,omitempty" label:"要核对的文件" desc:"只问在线的主机"`
}

type InspectFile struct {
	Path   string `json:"path" label:"文件路径" required:"true" desc:"主机上的绝对路径，和文件分发填的一样"`
	SHA256 string `json:"sha256" label:"预期摘要" required:"true" desc:"64 位十六进制"`
}

type Inspection struct {
	InspectedAt time.Time     `json:"inspectedAt" label:"巡检时间"`
	Items       []HostFinding `json:"items" label:"每台主机的结果" required:"true"`
}

type HostFinding struct {
	HostID     string `json:"hostId" label:"主机编号"`
	Status     string `json:"status" label:"接入状态" enum:"online,offline,disabled,none,gone" desc:"none 没有接入，gone 主机已退役或删除"`
	FileStatus string `json:"fileStatus,omitempty" label:"文件核对" enum:"match,mismatch,missing,unchecked" desc:"没有要求核对文件时不返回"`
	Reason     string `json:"reason,omitempty" label:"未核对原因"`
	node       string
}

var sha256Syntax = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (in *InspectRequest) check() error {
	var fields httpx.FieldErrors
	if n := len(in.HostIDs); n < 1 || n > maxHosts {
		fields.Add("hostIds", "每批 1 至 32 台主机")
	}
	for _, id := range in.HostIDs {
		if id == "" || id != strings.TrimSpace(id) || strings.IndexByte(id, 0) >= 0 {
			fields.Add("hostIds", "请选择有效的主机")
			break
		}
	}
	slices.Sort(in.HostIDs)
	in.HostIDs = slices.Compact(in.HostIDs)
	if in.File != nil {
		if !agentproto.ValidOperationPath(in.File.Path) {
			fields.Add("file.path", "请填写文件的绝对路径")
		}
		if in.File.SHA256 = strings.ToLower(in.File.SHA256); !sha256Syntax.MatchString(in.File.SHA256) {
			fields.Add("file.sha256", "请填写 64 位十六进制的 SHA-256 摘要")
		}
	}
	return fields.Err()
}

var selectHosts = `SELECT t.id,coalesce(n.id,''),CASE WHEN h.id IS NULL THEN 'gone' WHEN n.id IS NULL THEN 'none' WHEN n.disabled_at IS NOT NULL THEN 'disabled'
 WHEN ` + hostref.AgentResponding("n") + ` THEN 'online' ELSE 'offline' END
 FROM unnest($2::text[]) t(id) LEFT JOIN cmdb_hosts h ON h.environment_id=$1 AND h.id=t.id AND ` + hostref.InUse("h") + `
 LEFT JOIN node_agents n ON n.environment_id=$1 AND n.host_asset_id=h.id AND n.retired_at IS NULL AND n.token_hash<>'' ORDER BY t.id`

func (a API) inspect(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Edit(w, r)
	if !ok {
		return
	}
	var in InspectRequest
	if !httpx.DecodeLimit(w, r, &in, envapi.MaxBodyBytes) {
		return
	}
	if err := in.check(); err != nil {
		envapi.Fail(w, err, "")
		return
	}
	detail := map[string]any{"hosts": len(in.HostIDs)}
	if in.File != nil {
		detail["file"] = in.File.Path
	}
	out := Inspection{InspectedAt: time.Now().UTC()}
	if !scope.Write(w, r, "", func(tx *sql.Tx) error {
		var err error
		out.Items, err = store.Rows(r.Context(), tx, func(row *sql.Rows, f *HostFinding) error { return row.Scan(&f.HostID, &f.node, &f.Status) }, selectHosts, scope.Env, pq.Array(in.HostIDs))
		if err != nil {
			return err
		}
		return scope.Audit(r.Context(), tx, "node.inspect", scope.Env, detail)
	}) {
		return
	}
	var err error
	if in.File != nil {
		err = a.checkFile(r.Context(), scope, *in.File, out.Items)
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (a API) checkFile(ctx context.Context, scope envapi.Scope, file InspectFile, items []HostFinding) error {
	var nodes []string
	for i := range items {
		items[i].FileStatus = "unchecked"
		if items[i].Status == "online" {
			nodes = append(nodes, items[i].node)
		}
	}
	if len(nodes) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, fileWait)
	defer cancel()
	answers, err := a.CheckFiles(ctx, scope.DB, scope.Env, nodes, file.Path, file.SHA256)
	if err != nil {
		return err
	}
	for i := range items {
		item := &items[i]
		if item.Status != "online" {
			continue
		}
		answer, answered := answers[item.node]
		switch {
		case !answered:
			item.Reason = "节点没有在时限内完成核对，请稍后复查"
		case answer.FileState != "":
			item.FileStatus = answer.FileState
		default:
			item.Reason = cmp.Or(answer.Message, "节点没有给出核对结论，请复查")
		}
	}
	return nil
}
