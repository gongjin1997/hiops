package api

import (
	"context"
	"database/sql"
	"hiops/internal/iam/perm"
	"net/http"
	"time"

	"hiops/internal/deploy/stack"
	"hiops/internal/httpx"
)

const recentDeploymentLimit = 8

// RecentDeployments 区分尚未创建堆栈与没有可核对开始时间的部署。
type RecentDeployments struct {
	EnvID     string             `json:"envId" label:"环境编号" required:"true"`
	HasStacks bool               `json:"hasStacks" label:"有可见堆栈" required:"true"`
	Items     []RecentDeployment `json:"items" label:"最近部署" required:"true"`
}

// RecentDeployment 只返回首页跳转与展示所需信息。
type RecentDeployment struct {
	ID          string    `json:"id" label:"堆栈编号" required:"true"`
	Name        string    `json:"name" label:"堆栈名称" required:"true"`
	ServiceName string    `json:"serviceName,omitempty" label:"服务名称"`
	Kind        string    `json:"kind" label:"堆栈类型" enum:"template,run-group" required:"true"`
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
	rows, err := tx.QueryContext(ctx, `SELECT d.id,d.name,d.service_name,
 CASE WHEN d.run_group_id<>'' THEN 'run-group' ELSE 'template' END,r.status,r.started_at
 FROM exec_runs r JOIN deploy_stacks d ON `+stack.RunJoin+`
 WHERE r.environment_id=$1
 AND r.started_at >= '1971-01-01 00:00:00+00' AND r.started_at < '10000-01-01 00:00:00+00'
 AND lower(d.id) NOT IN ('.','..','new','app','run-groups') AND d.id=btrim(d.id) AND d.id !~ '[/\\]'
 ORDER BY r.started_at DESC,d.seq DESC LIMIT $2`, scope.env, recentDeploymentLimit)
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
	page.HasStacks = len(page.Items) > 0
	if !page.HasStacks {
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM deploy_stacks)`).Scan(&page.HasStacks)
	}
	return page, err
}
