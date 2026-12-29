package k8s

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"hiops/internal/audit"
	"hiops/internal/delivery/version"
	"hiops/internal/httpx"
	"hiops/internal/store"

	"github.com/lib/pq"
)

const (
	RevisionStatusActive     = "active"
	RevisionStatusPending    = "pending"
	RevisionStatusSuperseded = "superseded"
	RevisionStatusIgnored    = "ignored"

	LabelManagedBy = "app.kubernetes.io/managed-by"
	LabelEnv       = "hiops.io/env"
	LabelService   = "hiops.io/service"
	LabelRevision  = "hiops.io/revision"
)

// AllowedResourceKinds is the exact P5-20 #4 whitelist of namespace-scoped Kubernetes
// resource kinds accepted by container manifest revisions and Server-Side Apply.
// Cluster-scoped kinds (ClusterRole, Namespace, PersistentVolume, CRD, etc.) are rejected.
var AllowedResourceKinds = map[string]string{
	"Deployment":              "/apis/apps/v1/namespaces/%s/deployments",
	"StatefulSet":             "/apis/apps/v1/namespaces/%s/statefulsets",
	"DaemonSet":               "/apis/apps/v1/namespaces/%s/daemonsets",
	"Job":                     "/apis/batch/v1/namespaces/%s/jobs",
	"CronJob":                 "/apis/batch/v1/namespaces/%s/cronjobs",
	"Service":                 "/api/v1/namespaces/%s/services",
	"ConfigMap":               "/api/v1/namespaces/%s/configmaps",
	"Secret":                  "/api/v1/namespaces/%s/secrets",
	"Ingress":                 "/apis/networking.k8s.io/v1/namespaces/%s/ingresses",
	"PersistentVolumeClaim":   "/api/v1/namespaces/%s/persistentvolumeclaims",
	"ServiceAccount":          "/api/v1/namespaces/%s/serviceaccounts",
	"HorizontalPodAutoscaler": "/apis/autoscaling/v2/namespaces/%s/horizontalpodautoscalers",
}

// ResourceCollectionPath returns the Kubernetes REST collection path for a whitelisted
// namespace-scoped kind, or an error for disallowed / cluster-scoped kinds.
func ResourceCollectionPath(kind, ns string) (string, error) {
	tmpl, ok := AllowedResourceKinds[strings.TrimSpace(kind)]
	if !ok {
		return "", fmt.Errorf("不支持或不允许的 Kubernetes 资源类型（仅允许命名空间级白名单对象）: %s", kind)
	}
	ns = strings.TrimSpace(ns)
	if ns == "" {
		ns = "default"
	}
	return fmt.Sprintf(tmpl, ns), nil
}

var manifestParamPlaceholderRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

func manifestParamValue(params map[string]string, key string) (string, bool) {
	value := params[key]
	return value, strings.TrimSpace(value) != ""
}

// SubstituteManifestParams replaces every ${KEY} placeholder with values from params.
// Missing keys fail closed and are reported in deterministic order (P5-20 #4 / B24).
func SubstituteManifestParams(raw string, params map[string]string) (string, error) {
	var missing []string
	seenMissing := map[string]bool{}
	replaced := manifestParamPlaceholderRe.ReplaceAllStringFunc(raw, func(match string) string {
		key := match[2 : len(match)-1] // The regexp already matched ${KEY}.
		if val, ok := manifestParamValue(params, key); ok {
			return val
		}
		if !seenMissing[key] {
			seenMissing[key] = true
			missing = append(missing, key)
		}
		return match
	})
	if len(missing) > 0 {
		sort.Strings(missing)
		return "", fmt.Errorf("容器清单引用了未定义或为空的参数：%s", strings.Join(missing, "、"))
	}
	return replaced, nil
}

// ValidateManifestYAML parses multi-doc YAML and enforces that every object is one of
// the 12 allowed namespace-scoped Kubernetes kinds with a non-empty metadata.name.
// Placeholders (${PARAM}) are safely normalized during save-time validation.
func ValidateManifestYAML(raw []byte) ([]map[string]any, error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil, errors.New("容器清单内容不能为空")
	}
	sanitized := manifestParamPlaceholderRe.ReplaceAllString(string(raw), "hiops-param-placeholder")
	docs, err := ParseMultiYAMLManifest([]byte(sanitized))
	if err != nil {
		return nil, err
	}
	if err := validateManifestDocuments(docs); err != nil {
		return nil, err
	}
	return docs, nil
}

func validateManifestDocuments(docs []map[string]any) error {
	if len(docs) == 0 {
		return errors.New("容器应用快照缺少渲染对象")
	}
	for idx, doc := range docs {
		kind, _ := doc["kind"].(string)
		kind = strings.TrimSpace(kind)
		if kind == "" {
			return fmt.Errorf("容器清单第 %d 个对象缺少 kind", idx+1)
		}
		if _, ok := AllowedResourceKinds[kind]; !ok {
			return fmt.Errorf("容器清单第 %d 个对象不允许使用资源类型 %s（仅支持命名空间级对象）", idx+1, kind)
		}
		meta, _ := doc["metadata"].(map[string]any)
		if meta == nil {
			return fmt.Errorf("容器清单第 %d 个对象（%s）缺少 metadata", idx+1, kind)
		}
		name, _ := meta["name"].(string)
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("容器清单第 %d 个对象（%s）缺少 metadata.name", idx+1, kind)
		}
	}
	return nil
}

// RenderOptions controls platform-side container manifest rendering (P5-20 #4 / B24).
type RenderOptions struct {
	EnvID            string
	ServiceName      string
	RevisionID       string
	Namespace        string
	Replicas         int
	Spec             map[string]string
	RegistryHost     string
	Params           map[string]string
	VersionArtifacts []version.ArtifactEntry
}

// RenderedBundle is the deterministic output of platform-side manifest rendering.
type RenderedBundle struct {
	Namespace       string           `json:"namespace"`
	Docs            []map[string]any `json:"docs"`
	RenderDigest    string           `json:"renderDigest"`
	RewrittenImages []string         `json:"rewrittenImages"`
	images          map[string]versionImage
}

// RenderManifests renders a container manifest revision on the platform:
//  1. Substitutes ${PARAM} placeholders from frozen site/service parameters (fail-closed if missing);
//  2. Validates all documents against the 12-kind namespace-scoped whitelist;
//  3. Injects namespace & HiOPS ownership labels on every object;
//  4. Rewrites workload container images (matching version image artifacts + env registry host)
//     and injects Site Planning replicas & CPU/memory specs;
//  5. Computes a canonical SHA-256 renderDigest bound into the frozen delivery plan.
func RenderManifests(rawYAML []byte, opts RenderOptions) (RenderedBundle, error) {
	substituted, err := SubstituteManifestParams(string(rawYAML), opts.Params)
	if err != nil {
		return RenderedBundle{}, err
	}
	bundle, err := renderSubstituted(substituted, opts)
	if err != nil && manifestParamPlaceholderRe.Match(rawYAML) {
		// Parser diagnostics can quote the expanded input. Plan issues
		// and execution records may only contain the parameter names.
		return RenderedBundle{}, errors.New("代入参数后容器清单无效，请核对参数值、YAML 格式与资源类型")
	}
	return bundle, err
}

func renderSubstituted(substituted string, opts RenderOptions) (RenderedBundle, error) {
	docs, err := ParseMultiYAMLManifest([]byte(substituted))
	if err != nil {
		return RenderedBundle{}, err
	}
	ns := strings.TrimSpace(opts.Namespace)
	if ns == "" {
		ns = "default"
	}

	images := indexImages(opts)
	var rewrittenImages []string
	for idx, doc := range docs {
		kind, _ := doc["kind"].(string)
		kind = strings.TrimSpace(kind)
		if _, ok := AllowedResourceKinds[kind]; !ok {
			return RenderedBundle{}, fmt.Errorf("容器清单第 %d 个对象不允许使用资源类型 %s（仅支持命名空间级对象）", idx+1, kind)
		}
		meta, _ := doc["metadata"].(map[string]any)
		if meta == nil {
			return RenderedBundle{}, fmt.Errorf("容器清单第 %d 个对象（%s）缺少 metadata", idx+1, kind)
		}
		name, _ := meta["name"].(string)
		if strings.TrimSpace(name) == "" {
			return RenderedBundle{}, fmt.Errorf("容器清单第 %d 个对象（%s）缺少 metadata.name", idx+1, kind)
		}
		docNS, _ := meta["namespace"].(string)
		if strings.TrimSpace(docNS) == "" {
			docNS = ns
			meta["namespace"] = docNS
		}
		labels, _ := meta["labels"].(map[string]any)
		if labels == nil {
			labels = map[string]any{}
			meta["labels"] = labels
		}
		labels[LabelManagedBy] = "hiops"
		if strings.TrimSpace(opts.EnvID) != "" {
			labels[LabelEnv] = strings.TrimSpace(opts.EnvID)
		}
		if strings.TrimSpace(opts.ServiceName) != "" {
			labels[LabelService] = strings.TrimSpace(opts.ServiceName)
		}
		if strings.TrimSpace(opts.RevisionID) != "" {
			labels[LabelRevision] = strings.TrimSpace(opts.RevisionID)
		}

		switch kind {
		case "Deployment", "StatefulSet", "DaemonSet", "Job", "CronJob":
			rw, err := patchWorkloadContainers(doc, kind, opts, images)
			if err != nil {
				return RenderedBundle{}, err
			}
			rewrittenImages = append(rewrittenImages, rw...)
		}
	}

	canonical, err := json.Marshal(docs)
	if err != nil {
		return RenderedBundle{}, err
	}
	sum := sha256.Sum256(canonical)
	return RenderedBundle{
		Namespace:       ns,
		Docs:            docs,
		RenderDigest:    hex.EncodeToString(sum[:]),
		RewrittenImages: rewrittenImages,
		images:          images,
	}, nil
}

func patchWorkloadContainers(doc map[string]any, kind string, opts RenderOptions, images map[string]versionImage) ([]string, error) {
	spec, _ := doc["spec"].(map[string]any)
	if spec == nil {
		spec = map[string]any{}
		doc["spec"] = spec
	}
	if opts.Replicas > 0 && (kind == "Deployment" || kind == "StatefulSet") {
		spec["replicas"] = opts.Replicas
	}
	podSpec := workloadPodSpec(spec, kind == "CronJob")
	var rewritten []string
	for _, field := range []string{"initContainers", "containers"} {
		containers, _ := podSpec[field].([]any)
		for _, rawC := range containers {
			c, ok := rawC.(map[string]any)
			if !ok {
				continue
			}
			if img, ok := c["image"].(string); ok && strings.TrimSpace(img) != "" {
				repo := imageRepository(img)
				name := imageName(repo)
				if a, ok := images[name]; ok {
					if a.conflict {
						return nil, fmt.Errorf("镜像 %s 有多个冲突的制品，请核对所属服务和版本", name)
					}
					img = repo + a.suffix
				}
				nextImg := RewriteImageRegistry(img, opts.RegistryHost)
				c["image"] = nextImg
				rewritten = append(rewritten, nextImg)
			}
			if field == "containers" && len(opts.Spec) > 0 {
				injectContainerResources(c, opts.Spec)
			}
		}
	}
	return rewritten, nil
}

func workloadPodSpec(spec map[string]any, cron bool) map[string]any {
	if cron {
		jt, _ := spec["jobTemplate"].(map[string]any)
		spec, _ = jt["spec"].(map[string]any)
	}
	tpl, _ := spec["template"].(map[string]any)
	pod, _ := tpl["spec"].(map[string]any)
	return pod
}

type versionImage struct {
	suffix          string
	local, conflict bool
}

// 本服务的同名制品优先于共享制品。同一范围有冲突时，只有引用该镜像才报错。
func indexImages(opts RenderOptions) map[string]versionImage {
	images := make(map[string]versionImage)
	for _, a := range opts.VersionArtifacts {
		service := a.ServiceName
		if a.Type != "image" || service != "" && service != opts.ServiceName {
			continue
		}
		name := imageName(imageRepository(a.Name))
		if name == "" {
			name = imageName(imageRepository(a.Path))
		}
		old, found := images[name]
		local := service != ""
		if name == "" || old.local && !local {
			continue
		}
		suffix := ""
		if tag := strings.TrimSpace(a.Version); tag != "" {
			suffix = ":" + tag
		}
		digest := strings.ToLower(strings.TrimSpace(a.ChecksumSHA256))
		if len(digest) == sha256.Size*2 {
			if _, err := hex.DecodeString(digest); err == nil {
				suffix += "@sha256:" + digest
			}
		}
		if suffix == "" {
			continue
		}
		conflict := found && local == old.local && (old.conflict || old.suffix != suffix)
		images[name] = versionImage{suffix: suffix, local: local, conflict: conflict}
	}
	return images
}

func imageRepository(ref string) string {
	repo, _, _ := strings.Cut(strings.TrimSpace(ref), "@")
	if colon := strings.LastIndexByte(repo, ':'); colon > strings.LastIndexByte(repo, '/') {
		repo = repo[:colon]
	}
	return repo
}

func imageName(repo string) string {
	return strings.ToLower(repo[strings.LastIndexByte(repo, '/')+1:])
}

func injectContainerResources(c map[string]any, planSpec map[string]string) {
	res, _ := c["resources"].(map[string]any)
	if res == nil {
		res = map[string]any{}
		c["resources"] = res
	}
	reqs, _ := res["requests"].(map[string]any)
	if reqs == nil {
		reqs = map[string]any{}
		res["requests"] = reqs
	}
	lims, _ := res["limits"].(map[string]any)
	if lims == nil {
		lims = map[string]any{}
		res["limits"] = lims
	}
	for _, key := range []string{"cpu", "memory"} {
		request, limit := planSpec[key], planSpec[key+"Limit"]
		if request != "" {
			reqs[key] = request
			if limit == "" {
				limit = request
			}
		}
		if limit != "" {
			lims[key] = limit
		}
	}
}

// ManifestRevision represents one persisted revision of an environment service's container manifest.
type ManifestRevision struct {
	ID              string     `json:"id" label:"修订编号"`
	EnvID           string     `json:"envId" label:"环境编号"`
	ServiceName     string     `json:"serviceName" label:"服务名称"`
	Revision        int        `json:"revision" label:"修订序号"`
	Status          string     `json:"status" label:"状态" enum:"active,pending,superseded,ignored"`
	Content         string     `json:"content" label:"容器清单内容"`
	ContentSHA256   string     `json:"contentSha256" label:"内容摘要"`
	SourceKind      string     `json:"sourceKind" label:"来源类型"`
	SourceVersionID string     `json:"sourceVersionId,omitempty" label:"来源版本编号"`
	SourceVersion   string     `json:"sourceVersion,omitempty" label:"来源版本号"`
	Summary         string     `json:"summary,omitempty" label:"变更说明"`
	CreatedBy       string     `json:"createdBy,omitempty" label:"创建人"`
	DecidedBy       string     `json:"decidedBy,omitempty" label:"确认人"`
	DecidedAt       *time.Time `json:"decidedAt,omitempty" label:"确认时间"`
	CreatedAt       time.Time  `json:"createdAt" label:"创建时间"`
}

// EnvServiceManifestSummary summarizes one service's active and pending container manifest state.
type EnvServiceManifestSummary struct {
	ServiceName      string            `json:"serviceName" label:"服务名称"`
	ActiveRevision   *ManifestRevision `json:"activeRevision,omitempty" label:"当前采用修订"`
	PendingCount     int               `json:"pendingCount" label:"待确认提议数"`
	LatestPending    *ManifestRevision `json:"latestPending,omitempty" label:"最新待确认提议"`
	TotalRevisions   int               `json:"totalRevisions" label:"历史修订总数"`
	LastRenderDigest string            `json:"lastRenderDigest,omitempty" label:"最近应用渲染摘要"`
}

type ManifestServiceList struct {
	Items []EnvServiceManifestSummary `json:"items" label:"容器服务清单" required:"true"`
}

type ManifestRevisionList struct {
	Items []ManifestRevision `json:"items" label:"清单修订" required:"true"`
}

// AppliedSnapshot stores the last successfully applied rendered objects for (env, service).
type AppliedSnapshot struct {
	EnvID        string           `json:"envId"`
	ServiceName  string           `json:"serviceName"`
	RevisionID   string           `json:"revisionId"`
	RenderDigest string           `json:"renderDigest"`
	Namespace    string           `json:"namespace"`
	RenderedDocs []map[string]any `json:"renderedDocs"`
	AppliedRunID string           `json:"appliedRunId"`
	UpdatedAt    time.Time        `json:"updatedAt"`
}

func sha256String(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func scanManifestRevision(scanner interface{ Scan(...any) error }, extra ...any) (ManifestRevision, error) {
	var r ManifestRevision
	var decidedAt sql.NullTime
	fields := []any{
		&r.ID, &r.EnvID, &r.ServiceName, &r.Revision, &r.Status,
		&r.Content, &r.ContentSHA256, &r.SourceKind, &r.SourceVersionID, &r.SourceVersion,
		&r.Summary, &r.CreatedBy, &r.DecidedBy, &decidedAt, &r.CreatedAt,
	}
	if err := scanner.Scan(append(fields, extra...)...); err != nil {
		return ManifestRevision{}, err
	}
	if decidedAt.Valid {
		t := decidedAt.Time.UTC()
		r.DecidedAt = &t
	}
	r.CreatedAt = r.CreatedAt.UTC()
	return r, nil
}

const manifestRevisionCols = `id, environment_id, service_name, revision, status, content, content_sha256,
 source_kind, source_version_id, source_version, summary, created_by, decided_by, decided_at, created_at`

// 清单摘要和最近应用记录必须来自同一快照。按服务统计全部修订，
// 只取生效和最新待确认两行。若只剩历史修订，保留服务和总数。
func ListEnvManifests(ctx context.Context, db *sql.DB, envID string) ([]EnvServiceManifestSummary, error) {
	out := []EnvServiceManifestSummary{}
	err := store.EachRow(ctx, db, func(rows *sql.Rows) error {
		var item EnvServiceManifestSummary
		rev, err := scanManifestRevision(rows, &item.TotalRevisions, &item.PendingCount, &item.LastRenderDigest)
		if err != nil {
			return err
		}
		if len(out) == 0 || out[len(out)-1].ServiceName != rev.ServiceName {
			item.ServiceName = rev.ServiceName
			out = append(out, item)
		}
		sum := &out[len(out)-1]
		switch rev.Status {
		case RevisionStatusActive:
			sum.ActiveRevision = &rev
		case RevisionStatusPending:
			sum.LatestPending = &rev
		}
		return nil
	}, `WITH stats AS (
 SELECT environment_id,service_name,count(*) AS total,count(*) FILTER (WHERE status='pending') AS pending,
    max(revision) FILTER (WHERE status='active') AS active_rev,
    max(revision) FILTER (WHERE status='pending') AS pending_rev,
    max(revision) AS recent_rev
 FROM delivery_k8s_manifest_revisions WHERE environment_id=$1 GROUP BY environment_id,service_name
)
SELECT `+manifestRevisionCols+`,total,pending,coalesce(render_digest,'')
 FROM stats JOIN delivery_k8s_manifest_revisions USING(environment_id,service_name)
 LEFT JOIN delivery_k8s_applied_snapshots USING(environment_id,service_name)
 WHERE revision IN (coalesce(active_rev,pending_rev,recent_rev),pending_rev)
 ORDER BY service_name,revision DESC`, envID)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ListServiceRevisions returns all manifest revisions for (envID, serviceName), newest first.
func ListServiceRevisions(ctx context.Context, db *sql.DB, envID, serviceName string) ([]ManifestRevision, error) {
	return store.Rows(ctx, db, func(rows *sql.Rows, item *ManifestRevision) error {
		var err error
		*item, err = scanManifestRevision(rows)
		return err
	}, `SELECT `+manifestRevisionCols+`
FROM delivery_k8s_manifest_revisions
WHERE environment_id=$1 AND service_name=$2
ORDER BY revision DESC`, envID, serviceName)
}

// LockActiveRevisionsTx pins the adopted revisions while a workflow
// binds its execution. A pending proposal never replaces the active one.
func LockActiveRevisionsTx(ctx context.Context, tx *sql.Tx, envID string, services []string) (map[string]ManifestRevision, error) {
	active := make(map[string]ManifestRevision, len(services))
	err := store.EachRow(ctx, tx, func(rows *sql.Rows) error {
		revision, err := scanManifestRevision(rows)
		if err != nil {
			return err
		}
		active[revision.ServiceName] = revision
		return nil
	}, `SELECT `+manifestRevisionCols+`
 FROM delivery_k8s_manifest_revisions
 WHERE environment_id=$1 AND service_name=ANY($2) AND status='active'
 ORDER BY service_name FOR SHARE`, envID, pq.Array(services))
	if err != nil {
		return nil, err
	}
	return active, nil
}

// GetRevisionByID loads one manifest revision by ID ensuring it belongs to envID (and optional serviceName).
func GetRevisionByID(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, envID, serviceName, revisionID string) (ManifestRevision, error) {
	q := `SELECT ` + manifestRevisionCols + ` FROM delivery_k8s_manifest_revisions WHERE id=$1 AND environment_id=$2`
	args := []any{revisionID, envID}
	if strings.TrimSpace(serviceName) != "" {
		q += ` AND service_name=$3`
		args = append(args, strings.TrimSpace(serviceName))
	}
	rev, err := scanManifestRevision(db.QueryRowContext(ctx, q, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return ManifestRevision{}, sql.ErrNoRows
	}
	return rev, err
}

func beginRevisionWrite(ctx context.Context, db *sql.DB, envID, service string) (*sql.Tx, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "k8s_manifest:"+envID+":"+service); err != nil {
		tx.Rollback()
		return nil, err
	}
	return tx, nil
}

func nextRevision(ctx context.Context, tx *sql.Tx, envID, service string) (int, error) {
	var n int
	err := tx.QueryRowContext(ctx, `SELECT coalesce(max(revision),0)+1 FROM delivery_k8s_manifest_revisions WHERE environment_id=$1 AND service_name=$2`, envID, service).Scan(&n)
	return n, err
}

func manifestAudit(envID string, actor httpx.Actor, action, target string, detail map[string]any) audit.Event {
	return audit.Event{ProjectID: envID, ActorType: "user", ActorID: actor.ID, ActorName: cmp.Or(strings.TrimSpace(actor.Name), actor.Username),
		Action: action, ResourceType: "k8s_manifest", ResourceID: target, Detail: detail}
}

func commitRevision(ctx context.Context, tx *sql.Tx, rev ManifestRevision, actor httpx.Actor, action string) (ManifestRevision, error) {
	detail := map[string]any{"serviceName": rev.ServiceName, "revision": rev.Revision}
	if action == "k8s.manifest.save" {
		detail["sha256"] = rev.ContentSHA256
	} else {
		detail["sourceVersion"] = rev.SourceVersion
	}
	if err := audit.RecordEnv(ctx, tx, manifestAudit(rev.EnvID, actor, action, rev.ID, detail)); err != nil {
		return ManifestRevision{}, err
	}
	if err := tx.Commit(); err != nil {
		return ManifestRevision{}, err
	}
	return rev, nil
}

// CreateManualRevision validates content against the 12-kind namespace-scoped whitelist and
// persists a new active manifest revision, superseding the previous active revision.
func CreateManualRevision(ctx context.Context, db *sql.DB, envID, serviceName, content, summary string, actor httpx.Actor) (ManifestRevision, error) {
	envID = strings.TrimSpace(envID)
	serviceName = strings.TrimSpace(serviceName)
	if envID == "" || serviceName == "" {
		return ManifestRevision{}, errors.New("envId 与 serviceName 不能为空")
	}
	docs, err := ValidateManifestYAML([]byte(content))
	if err != nil || containsSecretMask(docs) {
		return ManifestRevision{}, errManifestContent
	}
	digest := sha256String(content)
	tx, err := beginRevisionWrite(ctx, db, envID, serviceName)
	if err != nil {
		return ManifestRevision{}, err
	}
	defer tx.Rollback()

	// Lock the selected catalog rows until the new revision commits. A
	// concurrent service removal must not orphan an accepted save.
	var present int
	err = tx.QueryRowContext(ctx, `SELECT 1 `+containerCatalog+`
 ORDER BY v.id LIMIT 1 FOR SHARE OF v,s`, envID, serviceName).Scan(&present)
	if errors.Is(err, sql.ErrNoRows) {
		return ManifestRevision{}, errManifestService
	}
	if err != nil {
		return ManifestRevision{}, err
	}
	nextRev, err := nextRevision(ctx, tx, envID, serviceName)
	if err != nil {
		return ManifestRevision{}, err
	}

	if _, err := tx.ExecContext(ctx, `UPDATE delivery_k8s_manifest_revisions
 SET status='superseded' WHERE environment_id=$1 AND service_name=$2 AND status='active'`, envID, serviceName); err != nil {
		return ManifestRevision{}, err
	}

	id := store.UID()
	if strings.TrimSpace(summary) == "" {
		summary = fmt.Sprintf("手工保存容器清单修订 R%d", nextRev)
	}
	rev, err := scanManifestRevision(tx.QueryRowContext(ctx, `INSERT INTO delivery_k8s_manifest_revisions(
 id, environment_id, service_name, revision, status, content, content_sha256, source_kind, summary, created_by, decided_by, decided_at
) VALUES($1,$2,$3,$4,'active',$5,$6,'manual',$7,$8,$8,now())
RETURNING `+manifestRevisionCols,
		id, envID, serviceName, nextRev, content, digest, strings.TrimSpace(summary), actor.ID))
	if err != nil {
		return ManifestRevision{}, err
	}
	return commitRevision(ctx, tx, rev, actor, "k8s.manifest.save")
}

// ProposeInitialManifests runs after a successful site save. A site edit
// must never revive an ignored proposal or replace an existing revision.
func ProposeInitialManifests(ctx context.Context, db *sql.DB, envID, product, versionID string, services []string, actorID string) error {
	files, err := version.SitePlanManifests(ctx, db, product, versionID, services)
	if err != nil {
		return err
	}
	var failures []error
	for _, file := range files {
		if _, _, err := createVersionProposal(ctx, db, envID, file.ServiceName, file.VersionID, file.Version, file.Content, actorID, true); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// CreateVersionProposal creates a 'pending' manifest revision proposal from a product version
// baseline without overwriting any active environment-customized revision (P5-20 #4).
func CreateVersionProposal(ctx context.Context, db *sql.DB, envID, serviceName, versionID, versionStr, content, actorID string) (ManifestRevision, bool, error) {
	return createVersionProposal(ctx, db, envID, serviceName, versionID, versionStr, content, actorID, false)
}

func createVersionProposal(ctx context.Context, db *sql.DB, envID, serviceName, versionID, versionStr, content, actorID string, initial bool) (ManifestRevision, bool, error) {
	envID = strings.TrimSpace(envID)
	serviceName = strings.TrimSpace(serviceName)
	if envID == "" || serviceName == "" || strings.TrimSpace(content) == "" {
		return ManifestRevision{}, false, nil
	}
	if _, err := ValidateManifestYAML([]byte(content)); err != nil {
		return ManifestRevision{}, false, err
	}
	digest := sha256String(content)
	tx, err := beginRevisionWrite(ctx, db, envID, serviceName)
	if err != nil {
		return ManifestRevision{}, false, err
	}
	defer tx.Rollback()

	// The first-save check belongs under the same service lock as insertion.
	// A retry of the same version also respects prior ignore/supersede
	// decisions. A new version can still propose previously ignored content.
	existing, err := scanManifestRevision(tx.QueryRowContext(ctx, `SELECT `+manifestRevisionCols+`
FROM delivery_k8s_manifest_revisions
WHERE environment_id=$1 AND service_name=$2 AND ($4 OR (content_sha256=$3
 AND (status IN ('active','pending') OR (source_version_id<>'' AND source_version_id=$5))))
ORDER BY revision DESC LIMIT 1`, envID, serviceName, digest, initial, versionID))
	if err == nil {
		return existing, false, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return ManifestRevision{}, false, err
	}

	nextRev, err := nextRevision(ctx, tx, envID, serviceName)
	if err != nil {
		return ManifestRevision{}, false, err
	}
	id := store.UID()
	summary := fmt.Sprintf("产品版本 %s 基线容器清单提议（待环境确认）", versionStr)
	rev, err := scanManifestRevision(tx.QueryRowContext(ctx, `INSERT INTO delivery_k8s_manifest_revisions(
 id, environment_id, service_name, revision, status, content, content_sha256, source_kind, source_version_id, source_version, summary, created_by
) VALUES($1,$2,$3,$4,'pending',$5,$6,'version_baseline',$7,$8,$9,$10)
RETURNING `+manifestRevisionCols,
		id, envID, serviceName, nextRev, content, digest, versionID, versionStr, summary, actorID))
	if err != nil {
		return ManifestRevision{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return ManifestRevision{}, false, err
	}
	return rev, true, nil
}

// ProposeManifestsOnVersionImport creates 'pending' container manifest proposals for every
// environment that has planned (or already manages) a container service contained in pv (P5-20 #4).
func ProposeManifestsOnVersionImport(ctx context.Context, db *sql.DB, pv version.ProductVersion, actorID string) error {
	return syncVersionProposals(ctx, db, "", pv, actorID)
}

// ProposeManifestsForEnv retries the post-import step for one authorized
// environment. An empty target must never fan a retry out to other sites.
func ProposeManifestsForEnv(ctx context.Context, db *sql.DB, envID string, pv version.ProductVersion, actorID string) error {
	if strings.TrimSpace(envID) == "" {
		return errors.New("重试清单同步需指定环境")
	}
	return syncVersionProposals(ctx, db, envID, pv, actorID)
}

func syncVersionProposals(ctx context.Context, db *sql.DB, envID string, pv version.ProductVersion, actorID string) error {
	if db == nil {
		return nil
	}
	var services []string
	for _, sv := range pv.Services {
		if sv.DeployMode == "container" || strings.TrimSpace(sv.ContainerManifest) != "" {
			services = append(services, sv.Name)
		}
	}
	if len(services) == 0 {
		return nil
	}
	if pv.ID == "" {
		return errors.New("同步清单需指定产品版本")
	}

	targets, err := proposalTargets(ctx, db, envID, pv.Product, services)
	if err != nil || len(targets) == 0 {
		return err
	}
	planned := make([]string, 0, len(targets))
	for name := range targets {
		planned = append(planned, name)
	}
	files, err := version.SitePlanManifests(ctx, db, pv.Product, pv.ID, planned)
	if err != nil {
		return err
	}
	// Missing/damaged baselines and individual write failures are recoverable.
	// Finish the other sites and let the import hook report a partial sync.
	failed := len(targets) - len(files)
	for _, file := range files {
		for _, target := range targets[file.ServiceName] {
			if _, _, err := CreateVersionProposal(ctx, db, target, file.ServiceName, file.VersionID, file.Version, file.Content, actorID); err != nil {
				failed++
			}
		}
	}
	if failed > 0 {
		return fmt.Errorf("产品版本清单同步有 %d 项失败", failed)
	}
	return nil
}

func proposalTargets(ctx context.Context, db *sql.DB, envID, product string, services []string) (map[string][]string, error) {
	targets := make(map[string][]string)
	err := store.EachRow(ctx, db, func(rows *sql.Rows) error {
		var service, target string
		if err := rows.Scan(&service, &target); err != nil {
			return err
		}
		targets[service] = append(targets[service], target)
		return nil
	}, `SELECT service_name,environment_id FROM (
 SELECT service_name,environment_id FROM delivery_site_service_bindings WHERE product=$1 AND service_name=ANY($2::text[])
 UNION
 SELECT r.service_name,r.environment_id FROM delivery_k8s_manifest_revisions r
  LEFT JOIN delivery_product_versions v ON v.id=r.source_version_id
  WHERE r.service_name=ANY($2::text[]) AND (r.source_version_id='' OR v.product=$1)
) t WHERE ($3='' OR environment_id=$3) AND environment_id<>'' ORDER BY service_name,environment_id`, product, pq.Array(services), envID)
	if err != nil {
		return nil, err
	}
	return targets, nil
}

var (
	errRevisionMissing    = errors.New("容器清单修订不存在")
	errRevisionNotPending = errors.New("只能忽略处于待确认状态的容器清单提议")
)

// DecideRevision 在同一把服务锁内决定修订状态并记录审计。采用历史修订也要重新校验内容。
func DecideRevision(ctx context.Context, db *sql.DB, envID, serviceName, revisionID, status string, actor httpx.Actor) (ManifestRevision, error) {
	tx, err := beginRevisionWrite(ctx, db, envID, serviceName)
	if err != nil {
		return ManifestRevision{}, err
	}
	defer tx.Rollback()
	target, err := scanManifestRevision(tx.QueryRowContext(ctx, `SELECT `+manifestRevisionCols+`
 FROM delivery_k8s_manifest_revisions WHERE id=$1 AND environment_id=$2 AND service_name=$3 FOR UPDATE`, revisionID, envID, serviceName))
	if errors.Is(err, sql.ErrNoRows) {
		return ManifestRevision{}, errRevisionMissing
	}
	if err != nil {
		return ManifestRevision{}, err
	}
	var action string
	switch status {
	case RevisionStatusActive:
		if _, err := ValidateManifestYAML([]byte(target.Content)); err != nil {
			return ManifestRevision{}, errManifestContent
		}
		action = "k8s.manifest.adopt"
		if target.Status == RevisionStatusActive {
			return commitRevision(ctx, tx, target, actor, action)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE delivery_k8s_manifest_revisions SET status='superseded'
 WHERE environment_id=$1 AND service_name=$2 AND status='active'`, envID, serviceName); err != nil {
			return ManifestRevision{}, err
		}
	case RevisionStatusIgnored:
		if target.Status != RevisionStatusPending {
			return ManifestRevision{}, errRevisionNotPending
		}
		action = "k8s.manifest.ignore"
	default:
		return ManifestRevision{}, errors.New("不支持的清单操作")
	}
	updated, err := scanManifestRevision(tx.QueryRowContext(ctx, `UPDATE delivery_k8s_manifest_revisions
 SET status=$2,decided_by=$3,decided_at=now() WHERE id=$1 RETURNING `+manifestRevisionCols, target.ID, status, actor.ID))
	if err != nil {
		return ManifestRevision{}, err
	}
	return commitRevision(ctx, tx, updated, actor, action)
}

// SaveAppliedSnapshot persists the last-known-good rendered Kubernetes objects for (envID, serviceName).
func SaveAppliedSnapshot(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, snap AppliedSnapshot) error {
	if db == nil || strings.TrimSpace(snap.EnvID) == "" || strings.TrimSpace(snap.ServiceName) == "" {
		return errors.New("容器应用快照缺少数据库、环境或服务")
	}
	if err := validateManifestDocuments(snap.RenderedDocs); err != nil {
		return err
	}
	rawDocs, err := json.Marshal(snap.RenderedDocs)
	if err != nil {
		return err
	}
	result, err := db.ExecContext(ctx, `INSERT INTO delivery_k8s_applied_snapshots(
 environment_id, service_name, revision_id, render_digest, namespace, rendered_docs, applied_run_id, updated_at
) VALUES($1,$2,$3,$4,$5,$6::jsonb,$7,now())
ON CONFLICT(environment_id, service_name) DO UPDATE SET
 revision_id=excluded.revision_id,
 render_digest=excluded.render_digest,
 namespace=excluded.namespace,
 rendered_docs=excluded.rendered_docs,
 applied_run_id=excluded.applied_run_id,
 updated_at=now()`,
		snap.EnvID, snap.ServiceName, snap.RevisionID, snap.RenderDigest, snap.Namespace, string(rawDocs), snap.AppliedRunID)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("容器应用快照未写入")
	}
	return nil
}

// 漂移检查与回滚读取同一份已应用快照。空对象、缺失标识或错误类型不能视作没有变更。
func appliedSnapshots(ctx context.Context, db *sql.DB, envID, service string) ([]AppliedSnapshot, error) {
	return store.Rows(ctx, db, func(rows *sql.Rows, snap *AppliedSnapshot) error {
		var raw []byte
		if err := rows.Scan(&snap.EnvID, &snap.ServiceName, &snap.RevisionID, &snap.RenderDigest, &snap.Namespace, &raw, &snap.AppliedRunID, &snap.UpdatedAt); err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &snap.RenderedDocs); err != nil {
			return fmt.Errorf("解析容器应用快照失败: %w", err)
		}
		snap.UpdatedAt = snap.UpdatedAt.UTC()
		return validateManifestDocuments(snap.RenderedDocs)
	}, `SELECT environment_id,service_name,revision_id,render_digest,namespace,rendered_docs,applied_run_id,updated_at
 FROM delivery_k8s_applied_snapshots WHERE environment_id=$1 AND ($2='' OR service_name=$2) ORDER BY service_name`, envID, service)
}

// LoadAppliedSnapshot loads the last-known-good rendered Kubernetes objects for (envID, serviceName).
func LoadAppliedSnapshot(ctx context.Context, db *sql.DB, envID, serviceName string) (AppliedSnapshot, bool, error) {
	if db == nil || serviceName == "" {
		return AppliedSnapshot{}, false, nil
	}
	items, err := appliedSnapshots(ctx, db, envID, serviceName)
	if err != nil || len(items) == 0 {
		return AppliedSnapshot{}, false, err
	}
	return items[0], true, nil
}
