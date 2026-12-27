package api

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"time"

	"hiops/internal/execution"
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
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	if r.URL.RawQuery != "" {
		httpx.Fail(w, http.StatusBadRequest, "最近部署不接受查询参数")
		return
	}
	readStackSnapshot(s, w, r, s.recentDeployments)
}

func (s *Service) recentDeployments(ctx context.Context, tx *sql.Tx, scope templateScope) (RecentDeployments, error) {
	page := RecentDeployments{EnvID: scope.env, Items: make([]RecentDeployment, 0, recentDeploymentLimit)}
	if s.ExecutionService != nil {
		var cursor recentCursor
		for len(page.Items) < recentDeploymentLimit {
			more, err := page.appendBatch(ctx, tx, scope, &cursor)
			if err != nil {
				return RecentDeployments{}, err
			}
			if !more {
				break
			}
		}
	}
	if len(page.Items) > 0 {
		page.HasStacks = true
		return page, nil
	}
	// 只有空结果才检查可见堆栈，不能通过其他应用的文档改变空状态。
	var f stackFilter
	for {
		batch, next, more, err := stackCandidates(ctx, tx, scope, f, 1)
		if err != nil {
			return RecentDeployments{}, err
		}
		if len(batch) > 0 || !more {
			page.HasStacks = len(batch) > 0
			return page, nil
		}
		f.before = next
	}
}

type recentCursor struct {
	at  *time.Time
	seq int64
	id  string
}

// 先按实际开始时间取候选。只读核对绑定所需的执行列，避免展开步骤、目标和重试历史。
// 已拒绝的候选也推进游标，相同微秒内按堆栈序号和编号倒序读取。
func (page *RecentDeployments) appendBatch(ctx context.Context, tx *sql.Tx, scope templateScope, cursor *recentCursor) (bool, error) {
	// 跨应用核对执行与堆栈的绑定。查到第二个就能判定绑定不唯一，
	// 提前按应用过滤会掩盖冲突。按执行逐条查可沿开始时间索引提前停止。
	const batchSize = recentDeploymentLimit * 2
	rows, err := tx.QueryContext(ctx, `SELECT d.id,d.seq,d.payload,r.id,r.environment_id,r.kind,r.actor,r.source_ref,r.inputs_json,r.status,r.started_at
 FROM exec_runs r
 CROSS JOIN LATERAL (
   SELECT candidate.*,count(*) OVER () AS bindings FROM (
     SELECT s.id,s.seq,s.payload FROM deploy_stacks s
     WHERE s.family='dp_stack_v1' AND s.payload->>'executionRunId'=r.id
     LIMIT 2
   ) candidate
 ) d
 WHERE d.bindings=1 AND r.environment_id=$1 AND r.kind='template'
 AND r.started_at >= '1971-01-01 00:00:00+00' AND r.started_at < '10000-01-01 00:00:00+00'
 AND ($2::timestamptz IS NULL OR (r.started_at,d.seq,d.id)<($2::timestamptz,$3::bigint,$4::text))
 ORDER BY r.started_at DESC,d.seq DESC,d.id DESC LIMIT $5`, scope.env, cursor.at, cursor.seq, cursor.id, batchSize)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var item RecentDeployment
		var raw, inputs []byte
		var run execution.Run
		if err := rows.Scan(&item.ID, &cursor.seq, &raw, &run.ID, &run.EnvID, &run.Kind, &run.Actor, &run.SourceRef, &inputs, &item.Status, &item.StartedAt); err != nil {
			return false, err
		}
		n++
		cursor.at, cursor.id = &item.StartedAt, item.ID
		var st StackRecord
		run.Inputs = inputs
		if !canLinkStack(item.ID) || !scope.boundRecord(item.ID, raw, &st) || !stackRunMatches(scope.env, st, &run) {
			continue
		}
		item.Name, item.ServiceName = st.Name, st.ServiceName
		item.Kind = "template"
		if st.RunGroupID != "" {
			item.Kind = "run-group"
		}
		page.Items = append(page.Items, item)
		if len(page.Items) == recentDeploymentLimit {
			break
		}
	}
	return n == batchSize, rows.Err()
}

func canLinkStack(id string) bool {
	switch strings.ToLower(id) {
	case "", ".", "..", "new", "app", "run-groups":
		return false
	}
	return strings.TrimSpace(id) == id && !strings.ContainsAny(id, "/\\")
}
