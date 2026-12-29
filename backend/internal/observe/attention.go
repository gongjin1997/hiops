package observe

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"slices"
	"time"

	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
)

const (
	attentionPath       = "/environments/{environment}/overview/attention"
	manifestAttention   = "manifest_revision"
	removalAttention    = "manual_removal"
	checkpointAttention = "workflow_checkpoint"
	expiredAttention    = "precheck_expired"
)

// OverviewAttention excludes failed prechecks already reported by business metrics.
type OverviewAttention struct {
	EnvID        string          `json:"envId" label:"环境编号" required:"true"`
	Total        int64           `json:"total" label:"待办总数" required:"true"`
	CountsByType AttentionCounts `json:"countsByType" label:"按类型统计" required:"true"`
	Items        []AttentionItem `json:"items" label:"可处理事项" required:"true"`
	NextCursor   string          `json:"nextCursor" label:"下一页游标" required:"true"`
}

type AttentionCounts struct {
	WorkflowCheckpoint int64 `json:"workflow_checkpoint" label:"等待检查点数" required:"true"`
	PrecheckExpired    int64 `json:"precheck_expired" label:"已过期预检数" required:"true"`
	ManifestRevision   int64 `json:"manifest_revision" label:"待确认清单修订数" required:"true"`
	ManualRemoval      int64 `json:"manual_removal" label:"待人工确认下线数" required:"true"`
}

// The client builds its own route from typed identifiers and refetches the
// selected object before offering an action. Do not return a URL or raw content.
type AttentionItem struct {
	RunID       string    `json:"runId,omitempty" label:"编排运行编号"`
	StepKey     string    `json:"stepKey,omitempty" label:"检查点键"`
	Product     string    `json:"product,omitempty" label:"产品"`
	VersionID   string    `json:"versionId,omitempty" label:"目标版本编号"`
	PrecheckID  string    `json:"precheckId,omitempty" label:"预检编号"`
	Key         string    `json:"key" label:"事项标识" required:"true"`
	Type        string    `json:"type" label:"事项类型" enum:"manifest_revision,manual_removal,workflow_checkpoint,precheck_expired" required:"true"`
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
	Actor string    `json:"actor"`
	Env   string    `json:"env"`
	At    time.Time `json:"at"`
	Type  string    `json:"type"`
	ID    string    `json:"id"`
}

func init() {
	openapi.RegisterFragment(openapi.Fragment{
		Name: "overview_attention",
		Operations: map[string]openapi.OperationOverride{
			"GET " + attentionPath: {
				Description: "只列本环境有权处理的清单修订、缩容下线、等待检查点和已通过但过期的预检。按时间、类型和编号倒序排列。总数和分类计数不受分页影响。",
				QueryParameters: []map[string]any{
					{"name": "limit", "in": "query", "description": "单页条数", "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": 200, "default": 5}},
					{"name": "cursor", "in": "query", "description": "同一账号和环境上一页返回的游标", "schema": map[string]any{"type": "string"}},
				},
			},
		},
	})
}

func (s *Service) overviewAttention(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := s.ProjectAuth(w, r, perm.LevelRead)
	if !ok {
		return
	}
	env := r.PathValue("environment")
	pg, ok := httpx.ReadCursorParams(w, r, "cursor", 5, httpx.MaxPageSize)
	if !ok {
		return
	}
	var cursor attentionCursor
	if raw := pg.Cursor; raw != "" {
		if httpx.DecodeCursor(raw, &cursor) != nil || httpx.EncodeCursor(cursor) != raw || cursor.Env != env || cursor.Actor != actor.ID || cursor.At.IsZero() || cursor.ID == "" ||
			(cursor.Type != manifestAttention && cursor.Type != removalAttention && cursor.Type != checkpointAttention && cursor.Type != expiredAttention) {
			httpx.FailCode(w, 400, httpx.ErrCodeBadRequest, "待办翻页游标无效，请从首页重新加载", map[string]any{"field": "cursor"})
			return
		}
	}
	out, err := s.readAttention(r.Context(), env, actor.ID, pg.Limit, cursor)
	if err != nil {
		httpx.ReadError(w, r, err)
		return
	}
	httpx.WriteJSON(w, 200, out)
}

// A version may belong to several projects with different deployed services (D-05).
// Only return a destination when exactly one usable (non-sealed) project in the same
// environment and product is covered by latest and has no newer covering precheck.
// Rollback and dialingTest sources are never inferred.
const precheckProjectSQL = `(SELECT CASE WHEN count(*)=1 THEN min(p.id) END
 FROM delivery_v2_projects p
 CROSS JOIN LATERAL (
  SELECT coalesce(jsonb_agg(DISTINCT i.service_name), '[]'::jsonb) AS services
  FROM delivery_v2_plan_items i
  WHERE i.environment_id=p.environment_id AND i.project_id=p.id
    AND i.to_version_id=latest.version_id AND i.action NOT IN ('skip','check')
 ) need
 WHERE p.environment_id=latest.environment_id AND p.product=latest.product
 AND latest.version_id<>'' AND p.target_version_id=latest.version_id
 AND p.scenario NOT IN ('dialingTest','rollback')
 AND p.status NOT IN ('accepted','abandoned')
 AND (
  jsonb_array_length(latest.services)=0
  OR (jsonb_array_length(need.services)>0 AND latest.services @> need.services)
 )
 AND NOT EXISTS (
  SELECT 1 FROM delivery_precheck_runs n
  WHERE n.environment_id=latest.environment_id AND n.version_id=latest.version_id
    AND (n.created_at,n.id)>(latest.created_at,latest.id)
    AND (
     CASE WHEN jsonb_typeof(n.services)='array' THEN jsonb_array_length(n.services) ELSE 0 END = 0
     OR (jsonb_array_length(need.services)>0 AND jsonb_typeof(n.services)='array' AND n.services @> need.services)
    )
 ))`

// Resolve the business version label only from a trusted, ready product version
// belonging to the same product. Mismatched, importing or missing records yield
// an empty string so raw IDs never leak.
const precheckVersionLabelSQL = `coalesce((SELECT btrim(v.version)
 FROM delivery_product_versions v
 WHERE v.id=latest.version_id
   AND v.product=latest.product
   AND v.product<>''
   AND v.status='ready'
   AND btrim(v.version)<>''
   AND v.version !~ '[[:cntrl:]]'), '')`

// Align with site.latestCoveringPrecheck (D-05): a newer run supersedes an older
// run for the same (environment_id, version_id) only when the newer run covers all
// services checked by the older run (empty services = whole version).
const precheckNotSuperseded = `NOT EXISTS (
  SELECT 1 FROM precheck_runs n
  WHERE n.environment_id=r.environment_id
    AND n.version_id=r.version_id
    AND (r.version_id<>'' OR n.product=r.product)
    AND (n.created_at,n.id)>(r.created_at,r.id)
    AND (
     jsonb_array_length(n.services)=0
     OR (jsonb_array_length(r.services)>0 AND n.services @> r.services)
    )
 )`

const attentionSQL = `WITH precheck_runs AS (
 SELECT id,environment_id,product,version_id,created_at,gate_satisfied,
        CASE WHEN jsonb_typeof(services)='array' THEN services ELSE '[]'::jsonb END AS services
 FROM delivery_precheck_runs WHERE $3 AND environment_id=$1 AND version_id<>''
), latest AS (
 SELECT r.id,r.environment_id,r.product,r.version_id,r.created_at,r.gate_satisfied,r.services
 FROM precheck_runs r
 WHERE ` + precheckNotSuperseded + `
), tasks AS MATERIALIZED (
 SELECT 'manifest_revision'::text AS kind, m.id, m.service_name, m.created_at AS at,
        m.revision, ''::text AS project_id, ''::text AS project_name, ''::text AS target_key,
 ''::text AS run_id,''::text AS step_key,''::text AS product,''::text AS version_id,''::text AS version_label
 FROM delivery_k8s_manifest_revisions m
 WHERE $2 AND m.environment_id=$1 AND m.status='pending'
 AND EXISTS (SELECT 1 FROM env_integrations WHERE scope=$1 AND kind='k8s_cluster' AND enabled)
 UNION ALL
 SELECT 'manual_removal', i.id, i.service_name, COALESCE(i.started_at, snap.created_at, p.updated_at),
        0, p.id, p.name, i.target_key,'','','','',''
 FROM delivery_v2_projects p
 JOIN delivery_v2_plan_items i ON i.project_id=p.id AND i.environment_id=p.environment_id
 LEFT JOIN delivery_v2_param_snapshots snap ON snap.id=p.param_snapshot_id AND snap.project_id=p.id
 JOIN delivery_live_inventory live ON live.environment_id=p.environment_id AND live.product=p.product
   AND live.service_name=i.service_name AND live.target_key=i.target_key
 WHERE $3 AND p.environment_id=$1 AND p.status NOT IN ('accepted','abandoned')
   AND i.action='remove' AND i.target_kind='host' AND NOT i.waived
   AND i.execution_status='pending_manual_confirm' AND i.script_name=''
   -- Match workflow.ConfirmItemRemoved and lockSourceTx without taking locks.
   AND live.target_kind='host'
   AND i.to_version_id<>'' AND live.version_id=i.to_version_id
   AND live.version=i.from_version AND live.version=i.to_version
   AND (live.artifact_digest='' OR live.artifact_digest=i.artifact_digest)
 UNION ALL
 SELECT 'workflow_checkpoint',r.id||':'||s.key,'',
        coalesce((SELECT at FROM flow_events e WHERE e.environment_id=r.environment_id
          AND e.run_id=r.id AND e.step=s.key AND e.action='waiting' ORDER BY e.seq DESC LIMIT 1),r.created_at),
        0,'','','',r.id,s.key,'','',''
 FROM flow_runs r JOIN flow_steps s ON s.environment_id=r.environment_id AND s.run_id=r.id
 WHERE $8 AND r.environment_id=$1 AND r.state='running' AND s.kind='checkpoint' AND s.state='waiting'
 UNION ALL
 SELECT 'precheck_expired',latest.id,'',latest.created_at+($9 * interval '1 microsecond'),
        0,` + precheckProjectSQL + `,'','','','',latest.product,latest.version_id,` + precheckVersionLabelSQL + `
 FROM latest WHERE gate_satisfied AND latest.created_at+($9 * interval '1 microsecond')<statement_timestamp()
), totals AS (
 SELECT count(*) FILTER (WHERE kind='manifest_revision') AS manifests,
        count(*) FILTER (WHERE kind='manual_removal') AS removals,
        count(*) FILTER (WHERE kind='workflow_checkpoint') AS checkpoints,
        count(*) FILTER (WHERE kind='precheck_expired') AS expired FROM tasks
), page AS (
 SELECT * FROM tasks
 WHERE $4::timestamptz IS NULL OR (at,kind,id)<($4,$5,$6)
 ORDER BY at DESC,kind DESC,id DESC LIMIT $7
)
SELECT manifests,removals,checkpoints,expired,page.at,coalesce(kind,''),coalesce(id,''),coalesce(service_name,''),
       coalesce(revision,0),coalesce(project_id,''),coalesce(project_name,''),coalesce(target_key,''),
       coalesce(run_id,''),coalesce(step_key,''),coalesce(product,''),coalesce(version_id,''),coalesce(version_label,'')
FROM totals LEFT JOIN page ON true ORDER BY page.at DESC,kind DESC,id DESC`

func (s *Service) readAttention(ctx context.Context, env, user string, limit int, cursor attentionCursor) (OverviewAttention, error) {
	out := OverviewAttention{EnvID: env, Items: []AttentionItem{}}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	// Resolve membership once in the same snapshot as the source rows. Each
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
	checkpoints := slices.Contains(grants, perm.PermFlowWorkflowRead) && slices.Contains(grants, perm.PermFlowWorkflowExecute)
	if !manifests && !removals && !checkpoints {
		return out, nil
	}
	var before *time.Time
	if !cursor.At.IsZero() {
		before = &cursor.At
	}
	var maxAge *int64
	if s.PrecheckMaxAge != nil {
		us := s.PrecheckMaxAge().Microseconds()
		maxAge = &us
	}
	rows, err := tx.QueryContext(ctx, attentionSQL, env, manifests, removals, before, cursor.Type, cursor.ID, limit+1, checkpoints, maxAge)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	var last attentionCursor
	for rows.Next() {
		var at sql.NullTime
		var id, versionLabel string
		var x AttentionItem
		counts := &out.CountsByType
		if err := rows.Scan(&counts.ManifestRevision, &counts.ManualRemoval, &counts.WorkflowCheckpoint, &counts.PrecheckExpired, &at, &x.Type, &id, &x.ServiceName, &x.Revision, &x.ProjectID, &x.ProjectName, &x.TargetKey, &x.RunID, &x.StepKey, &x.Product, &x.VersionID, &versionLabel); err != nil {
			return out, err
		}
		out.Total = counts.ManifestRevision + counts.ManualRemoval + counts.WorkflowCheckpoint + counts.PrecheckExpired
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
		case checkpointAttention:
			x.SourceLabel = "编排运行"
			x.StatusLabel = "待通过"
			x.Title = fmt.Sprintf("请确认编排运行「%s」的检查点「%s」", x.RunID, x.StepKey)
		case expiredAttention:
			x.PrecheckID = id
			x.SourceLabel = "部署前预检"
			x.StatusLabel = "已过期"
			switch {
			case x.Product != "" && versionLabel != "":
				x.Title = fmt.Sprintf("「%s」版本「%s」的预检已过期", x.Product, versionLabel)
			case x.Product != "":
				x.Title = fmt.Sprintf("「%s」的目标版本预检已过期", x.Product)
			case versionLabel != "":
				x.Title = fmt.Sprintf("版本「%s」的预检已过期", versionLabel)
			default:
				x.Title = "部署前预检已过期"
			}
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
		last = attentionCursor{Env: env, Actor: user, Type: x.Type, ID: id, At: x.At}
	}
	return out, rows.Err()
}
