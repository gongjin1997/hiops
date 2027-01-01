package api

import (
	"context"
	"database/sql"
	"hiops/internal/iam/perm"
	"net/http"
	"time"

	"hiops/internal/deploy/binding"
	"hiops/internal/httpx"
)

const recentDeploymentLimit = 8

// RecentDeployments 区分尚未发起部署与没有可核对开始时间的部署。
type RecentDeployments struct {
	EnvID          string             `json:"envId" label:"环境编号" required:"true"`
	HasDeployments bool               `json:"hasDeployments" label:"有可见部署" required:"true"`
	Items          []RecentDeployment `json:"items" label:"最近部署" required:"true"`
}

// RecentDeployment 只返回首页跳转与展示所需信息。
type RecentDeployment struct {
	ID          string    `json:"id" label:"部署编号" required:"true"`
	Name        string    `json:"name" label:"部署名称" required:"true"`
	ServiceName string    `json:"serviceName,omitempty" label:"服务或应用名称"`
	Kind        string    `json:"kind" label:"部署类型" enum:"template,run-group,release" required:"true"`
	Status      string    `json:"status" label:"执行状态" required:"true"`
	StartedAt   time.Time `json:"startedAt" label:"执行开始时间" required:"true"`
}

func (s *Service) handleRecentDeployments(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.open(w, r, perm.LevelRead)
	if !ok {
		return
	}
	if r.URL.RawQuery != "" {
		httpx.Fail(w, http.StatusBadRequest, "最近部署不接受查询参数")
		return
	}
	ctx := r.Context()
	tx, err := scope.snapshot(ctx)
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	defer tx.Rollback()
	page, err := scope.recentDeployments(ctx, tx)
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, page)
}

func (scope envScope) recentDeployments(ctx context.Context, tx *sql.Tx) (RecentDeployments, error) {
	page := RecentDeployments{EnvID: scope.env, Items: make([]RecentDeployment, 0, recentDeploymentLimit)}
	// 只读首页所需的列，不展开任务步骤、参数和尝试记录。
	rows, err := tx.QueryContext(ctx, `SELECT id,name,object_name,kind,status,started_at FROM (
 (SELECT d.id,d.name,d.service_name AS object_name,
 CASE WHEN d.run_group_id<>'' THEN 'run-group' ELSE 'template' END AS kind,r.status,r.started_at,d.seq
 FROM exec_runs r JOIN deploy_stacks d ON `+binding.RunJoin+`
 WHERE r.environment_id=$1 AND `+recentWindow("r.started_at", "d.id")+`
 ORDER BY r.started_at DESC,d.seq DESC,d.id DESC LIMIT $2)
 UNION ALL
 (SELECT id,name,application,'release',status,started_at,0::bigint
 FROM release_activity WHERE environment_id=$1 AND `+recentWindow("started_at", "id")+`
 ORDER BY started_at DESC,id DESC LIMIT $2)
 ) AS recent ORDER BY started_at DESC,seq DESC,id DESC LIMIT $2`, scope.env, recentDeploymentLimit)
	if err != nil {
		return RecentDeployments{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var item RecentDeployment
		if err := rows.Scan(&item.ID, &item.Name, &item.ServiceName, &item.Kind, &item.Status, &item.StartedAt); err != nil {
			return RecentDeployments{}, err
		}
		page.Items = append(page.Items, item)
	}
	if err := rows.Err(); err != nil {
		return RecentDeployments{}, err
	}
	page.HasDeployments = len(page.Items) > 0
	if !page.HasDeployments {
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM deploy_stacks WHERE environment_id=$1) OR EXISTS(SELECT FROM release_records WHERE environment_id=$1)`, scope.env).Scan(&page.HasDeployments)
	}
	return page, err
}

// 仅拼接上面两张表的固定列名，出现在首页的编号必须能安全用作详情页的路径段。
func recentWindow(start, id string) string {
	return start + ` >= '1971-01-01 00:00:00+00' AND ` + start + ` < '10000-01-01 00:00:00+00'
 AND lower(` + id + `) NOT IN ('.','..','new','app','run-groups') AND ` + id + `=btrim(` + id + `) AND ` + id + ` !~ '[/\\]'`
}
