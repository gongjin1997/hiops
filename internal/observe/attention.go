package observe

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
)

const (
	attentionPath     = "/environments/{project}/overview/attention"
	manifestAttention = "manifest_revision"
	removalAttention  = "manual_removal"
)

// OverviewAttention contains only the two actionable sources missing from
// the execution, precheck and incident feeds. Counts precede pagination.
type OverviewAttention struct {
	EnvID        string          `json:"envId" label:"环境编号" required:"true"`
	Total        int64           `json:"total" label:"两类待办总数" required:"true"`
	CountsByType AttentionCounts `json:"countsByType" label:"按类型统计" required:"true"`
	Items        []AttentionItem `json:"items" label:"可处理事项" required:"true"`
	NextCursor   string          `json:"nextCursor" label:"下一页游标" required:"true"`
}

type AttentionCounts struct {
	ManifestRevision int64 `json:"manifest_revision" label:"待确认清单修订数" required:"true"`
	ManualRemoval    int64 `json:"manual_removal" label:"待人工确认下线数" required:"true"`
}

// The client builds its own route from typed identifiers and refetches the
// selected object before offering an action. Do not return a URL or raw content.
type AttentionItem struct {
	Key         string    `json:"key" label:"事项标识" required:"true"`
	Type        string    `json:"type" label:"事项类型" enum:"manifest_revision,manual_removal" required:"true"`
	Title       string    `json:"title" label:"待办说明" required:"true"`
	StatusLabel string    `json:"statusLabel" label:"处理状态" required:"true"`
	SourceLabel string    `json:"sourceLabel" label:"来源" required:"true"`
	At          time.Time `json:"at" label:"发生时间" required:"true"`
	ServiceName string    `json:"serviceName" label:"服务名称" required:"true"`
	RevisionID  string    `json:"revisionId,omitempty" label:"清单修订编号"`
	Revision    int       `json:"revision,omitempty" label:"清单修订序号"`
	ProjectID   string    `json:"projectId,omitempty" label:"交付工程编号"`
	ProjectName string    `json:"projectName,omitempty" label:"交付工程名称"`
	PlanItemID  string    `json:"planItemId,omitempty" label:"下线计划项编号"`
	TargetKey   string    `json:"targetKey,omitempty" label:"下线主机"`
	Step        string    `json:"step,omitempty" label:"工程步骤"`
}

type attentionCursor struct {
	Env  string    `json:"env"`
	At   time.Time `json:"at"`
	Type string    `json:"type"`
	ID   string    `json:"id"`
}

func init() {
	openapi.RegisterFragment(openapi.Fragment{
		Name: "overview_attention",
		Operations: map[string]openapi.OperationOverride{
			"GET " + attentionPath: {
				Description: "只列本环境有权处理的清单修订及缩容下线。按时间、类型和编号倒序排列。总数和分类计数不受分页影响。",
				QueryParameters: []map[string]any{
					{"name": "limit", "in": "query", "description": "单页条数", "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": 200, "default": 5}},
					{"name": "cursor", "in": "query", "description": "同一环境上一页返回的游标", "schema": map[string]any{"type": "string"}},
				},
			},
		},
	})
}

func (s *Service) overviewAttention(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := s.ProjectAuth(w, r, "viewer")
	if !ok {
		return
	}
	env := r.PathValue("project")
	pg, ok := httpx.ReadCursorParams(w, r, 5, httpx.MaxPageSize)
	if !ok {
		return
	}
	var cursor attentionCursor
	if raw := strings.TrimSpace(r.URL.Query().Get("cursor")); raw != "" {
		if httpx.DecodeCursor(raw, &cursor) != nil || cursor.Env != env || cursor.At.IsZero() || cursor.ID == "" ||
			(cursor.Type != manifestAttention && cursor.Type != removalAttention) {
			httpx.FailCode(w, 400, httpx.ErrCodeBadRequest, "待办翻页游标无效，请从首页重新加载", map[string]any{"field": "cursor"})
			return
		}
	}
	out, err := s.readAttention(r.Context(), env, actor.ID, pg.Limit, cursor)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, out)
}

// Both business tables have globally unique primary keys. Each row is
// selected exactly once, with a one-to-one inventory join and no fan-out
// through execution targets or history. The latter cannot represent a
// scriptless removal, which can exist even without a kernel run.
const attentionSQL = `WITH tasks AS MATERIALIZED (
 SELECT 'manifest_revision'::text AS kind, m.id, m.service_name, m.created_at AS at,
        m.revision, ''::text AS project_id, ''::text AS project_name, ''::text AS target_key
 FROM delivery_k8s_manifest_revisions m
 WHERE $2 AND m.env_id=$1 AND m.status='pending'
 AND EXISTS (SELECT 1 FROM env_integrations WHERE scope=$1 AND kind='k8s_cluster' AND enabled)
 UNION ALL
 SELECT 'manual_removal', i.id, i.service_name, COALESCE(i.started_at, snap.created_at, p.updated_at),
        0, p.id, p.name, i.target_key
 FROM delivery_v2_projects p
 JOIN delivery_v2_plan_items i ON i.project_id=p.id AND i.env_id=p.env_id
 LEFT JOIN delivery_v2_param_snapshots snap ON snap.id=p.param_snapshot_id AND snap.project_id=p.id
 JOIN delivery_live_inventory live ON live.env_id=p.env_id AND live.product=p.product
   AND live.service_name=i.service_name AND live.target_key=i.target_key
 WHERE $3 AND p.env_id=$1 AND p.status NOT IN ('accepted','abandoned')
   AND i.action='remove' AND i.target_kind='host' AND NOT i.waived
   AND i.execution_status='pending_manual_confirm' AND i.script_name=''
   -- Match workflow.ConfirmItemRemoved and lockSourceTx without taking locks.
   AND live.target_kind='host' AND live.source_status<>'inferred'
   AND i.to_version_id<>'' AND live.version_id=i.to_version_id
   AND live.version=i.from_version AND live.version=i.to_version
   AND (live.artifact_digest='' OR live.artifact_digest=i.artifact_digest)
), totals AS (
 SELECT count(*) FILTER (WHERE kind='manifest_revision') AS manifests,
        count(*) FILTER (WHERE kind='manual_removal') AS removals FROM tasks
), page AS (
 SELECT * FROM tasks
 WHERE $4::timestamptz IS NULL OR (at,kind,id)<($4,$5,$6)
 ORDER BY at DESC,kind DESC,id DESC LIMIT $7
)
SELECT manifests,removals,page.at,coalesce(kind,''),coalesce(id,''),coalesce(service_name,''),
       coalesce(revision,0),coalesce(project_id,''),coalesce(project_name,''),coalesce(target_key,'')
FROM totals LEFT JOIN page ON true ORDER BY page.at DESC,kind DESC,id DESC`

func (s *Service) readAttention(ctx context.Context, env, user string, limit int, cursor attentionCursor) (OverviewAttention, error) {
	out := OverviewAttention{EnvID: env, Items: []AttentionItem{}}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	// Resolve membership once in the same snapshot as both sources. Each
	// item needs the destination read permission AND the action permission.
	access, err := iam.Evaluate(ctx, tx, iam.AuthzRequest{
		SubjectID: user, EnvID: env, ScopeType: perm.ScopeEnvironment, Permission: perm.PermObserveMetricRead,
	})
	if err != nil || !access.Allowed {
		return out, err
	}
	grants := perm.EnvPermissionsForLevel(access.MemberLevel)
	manifests := slices.Contains(grants, perm.PermConfigFileRead) && slices.Contains(grants, perm.PermConfigFileWrite)
	removals := slices.Contains(grants, perm.PermDeliveryProjectRead) && slices.Contains(grants, perm.PermDeliveryProjectExecute)
	if !manifests && !removals {
		return out, nil
	}
	var before *time.Time
	if !cursor.At.IsZero() {
		before = &cursor.At
	}
	rows, err := tx.QueryContext(ctx, attentionSQL, env, manifests, removals, before, cursor.Type, cursor.ID, limit+1)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	var last attentionCursor
	for rows.Next() {
		var at sql.NullTime
		var id string
		var x AttentionItem
		counts := &out.CountsByType
		if err := rows.Scan(&counts.ManifestRevision, &counts.ManualRemoval, &at, &x.Type, &id, &x.ServiceName, &x.Revision, &x.ProjectID, &x.ProjectName, &x.TargetKey); err != nil {
			return out, err
		}
		out.Total = counts.ManifestRevision + counts.ManualRemoval
		// An empty page retains the overall counts via the left join.
		if !at.Valid {
			continue
		}
		if len(out.Items) == limit {
			out.NextCursor = httpx.EncodeCursor(last)
			continue
		}
		x.At = at.Time.UTC()
		x.Key = x.Type + ":" + id
		switch x.Type {
		case manifestAttention:
			x.RevisionID = id
			x.SourceLabel = "容器清单"
			x.StatusLabel = "待确认修订"
			x.Title = fmt.Sprintf("请确认服务「%s」的第 %d 版容器清单", x.ServiceName, x.Revision)
		case removalAttention:
			x.PlanItemID = id
			x.Step = "deploy_run"
			x.SourceLabel = "交付工程"
			x.StatusLabel = "待人工确认下线"
			x.Title = fmt.Sprintf("请确认工程「%s」中服务「%s」已从主机「%s」下线", x.ProjectName, x.ServiceName, x.TargetKey)
		}
		out.Items = append(out.Items, x)
		last = attentionCursor{Env: env, Type: x.Type, ID: id, At: x.At}
	}
	return out, rows.Err()
}
