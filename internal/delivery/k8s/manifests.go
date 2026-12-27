package k8s

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hiops/internal/httpx"
	"regexp"
	"sort"
	"strings"
	"time"

	"hiops/internal/delivery/version"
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
	for idx, doc := range docs {
		kind, _ := doc["kind"].(string)
		kind = strings.TrimSpace(kind)
		if kind == "" {
			return nil, fmt.Errorf("容器清单第 %d 个对象缺少 kind", idx+1)
		}
		if _, ok := AllowedResourceKinds[kind]; !ok {
			return nil, fmt.Errorf("容器清单第 %d 个对象不允许使用资源类型 %s（仅支持命名空间级对象）", idx+1, kind)
		}
		meta, _ := doc["metadata"].(map[string]any)
		if meta == nil {
			return nil, fmt.Errorf("容器清单第 %d 个对象（%s）缺少 metadata", idx+1, kind)
		}
		name, _ := meta["name"].(string)
		if strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("容器清单第 %d 个对象（%s）缺少 metadata.name", idx+1, kind)
		}
	}
	return docs, nil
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
		case "Deployment", "StatefulSet":
			rw := patchWorkloadContainers(doc, opts.Replicas, opts.Spec, opts.RegistryHost, opts.VersionArtifacts, opts.ServiceName, false)
			rewrittenImages = append(rewrittenImages, rw...)
		case "DaemonSet", "Job":
			rw := patchWorkloadContainers(doc, 0, opts.Spec, opts.RegistryHost, opts.VersionArtifacts, opts.ServiceName, false)
			rewrittenImages = append(rewrittenImages, rw...)
		case "CronJob":
			rw := patchWorkloadContainers(doc, 0, opts.Spec, opts.RegistryHost, opts.VersionArtifacts, opts.ServiceName, true)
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
	}, nil
}

func patchWorkloadContainers(doc map[string]any, replicas int, planSpec map[string]string, registryHost string, versionArts []version.ArtifactEntry, serviceName string, isCronJob bool) []string {
	spec, _ := doc["spec"].(map[string]any)
	if spec == nil {
		spec = map[string]any{}
		doc["spec"] = spec
	}
	if replicas > 0 {
		spec["replicas"] = replicas
	}
	podSpec := workloadPodSpec(spec, isCronJob)
	if podSpec == nil {
		return nil
	}
	var rewritten []string
	for _, field := range []string{"initContainers", "containers"} {
		containers, _ := podSpec[field].([]any)
		for _, rawC := range containers {
			c, ok := rawC.(map[string]any)
			if !ok {
				continue
			}
			if img, ok := c["image"].(string); ok && strings.TrimSpace(img) != "" {
				resolvedImg := applyVersionImageArtifact(img, serviceName, versionArts)
				nextImg := RewriteImageRegistry(resolvedImg, registryHost)
				c["image"] = nextImg
				rewritten = append(rewritten, nextImg)
			}
			if field == "containers" && len(planSpec) > 0 {
				injectContainerResources(c, planSpec)
			}
		}
	}
	return rewritten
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

func imageArtifactName(a version.ArtifactEntry) string {
	name := imageBaseName(a.Name)
	if name == "" {
		name = imageBaseName(a.Path)
	}
	return name
}

func applyVersionImageArtifact(image, serviceName string, versionArts []version.ArtifactEntry) string {
	if len(versionArts) == 0 {
		return image
	}
	baseName := imageBaseName(image)
	var matched *version.ArtifactEntry
	for i := range versionArts {
		a := &versionArts[i]
		if !strings.EqualFold(strings.TrimSpace(a.Type), "image") {
			continue
		}
		artBase := imageArtifactName(*a)
		if (artBase != "" && strings.EqualFold(artBase, baseName)) ||
			(serviceName != "" && strings.EqualFold(strings.TrimSpace(a.ServiceName), serviceName) && (artBase == "" || strings.EqualFold(artBase, serviceName))) {
			matched = a
			break
		}
	}
	if matched == nil {
		return image
	}
	// Strip existing tag or @sha256 digest from image repo.
	repo := image
	if idx := strings.Index(repo, "@"); idx > 0 {
		repo = repo[:idx]
	}
	lastSlash := strings.LastIndex(repo, "/")
	if colon := strings.LastIndex(repo, ":"); colon > lastSlash {
		repo = repo[:colon]
	}
	ver := strings.TrimSpace(matched.Version)
	if ver != "" {
		repo = repo + ":" + ver
	}
	digest := strings.ToLower(strings.TrimSpace(matched.ChecksumSHA256))
	if len(digest) == 64 && isHexString(digest) {
		repo = repo + "@sha256:" + digest
	}
	return repo
}

func imageBaseName(ref string) string {
	ref = strings.TrimSpace(ref)
	if idx := strings.Index(ref, "@"); idx > 0 {
		ref = ref[:idx]
	}
	if slash := strings.LastIndex(ref, "/"); slash >= 0 {
		ref = ref[slash+1:]
	}
	if colon := strings.Index(ref, ":"); colon > 0 {
		ref = ref[:colon]
	}
	return strings.TrimSpace(ref)
}

func isHexString(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return len(s) > 0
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
	if cpu := strings.TrimSpace(planSpec["cpu"]); cpu != "" {
		reqs["cpu"] = cpu
		if lims["cpu"] == nil || strings.TrimSpace(planSpec["cpuLimit"]) == "" {
			lims["cpu"] = cpu
		}
	}
	if mem := strings.TrimSpace(planSpec["memory"]); mem != "" {
		reqs["memory"] = mem
		if lims["memory"] == nil || strings.TrimSpace(planSpec["memoryLimit"]) == "" {
			lims["memory"] = mem
		}
	}
	if cpuLim := strings.TrimSpace(planSpec["cpuLimit"]); cpuLim != "" {
		lims["cpu"] = cpuLim
	}
	if memLim := strings.TrimSpace(planSpec["memoryLimit"]); memLim != "" {
		lims["memory"] = memLim
	}
}

// ManifestRevision represents one persisted revision of an environment service's container manifest.
type ManifestRevision struct {
	ID              string     `json:"id" label:"修订编号"`
	EnvID           string     `json:"envId" label:"环境编号"`
	ServiceName     string     `json:"serviceName" label:"服务名称"`
	Revision        int        `json:"revision" label:"修订序号"`
	Status          string     `json:"status" label:"状态"`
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

func scanManifestRevision(scanner interface{ Scan(...any) error }) (ManifestRevision, error) {
	var r ManifestRevision
	var decidedAt sql.NullTime
	if err := scanner.Scan(
		&r.ID, &r.EnvID, &r.ServiceName, &r.Revision, &r.Status,
		&r.Content, &r.ContentSHA256, &r.SourceKind, &r.SourceVersionID, &r.SourceVersion,
		&r.Summary, &r.CreatedBy, &r.DecidedBy, &decidedAt, &r.CreatedAt,
	); err != nil {
		return ManifestRevision{}, err
	}
	if decidedAt.Valid {
		t := decidedAt.Time.UTC()
		r.DecidedAt = &t
	}
	r.CreatedAt = r.CreatedAt.UTC()
	return r, nil
}

const manifestRevisionCols = `id, env_id, service_name, revision, status, content, content_sha256,
 source_kind, source_version_id, source_version, summary, created_by, decided_by, decided_at, created_at`

// ListEnvManifests returns per-service summaries of active & pending container manifests in envID.
func ListEnvManifests(ctx context.Context, db *sql.DB, envID string) ([]EnvServiceManifestSummary, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+manifestRevisionCols+`
FROM delivery_k8s_manifest_revisions
WHERE env_id=$1
ORDER BY service_name ASC, revision DESC`, envID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	bySvc := map[string]*EnvServiceManifestSummary{}
	var order []string
	for rows.Next() {
		rev, serr := scanManifestRevision(rows)
		if serr != nil {
			return nil, serr
		}
		sum, ok := bySvc[rev.ServiceName]
		if !ok {
			sum = &EnvServiceManifestSummary{ServiceName: rev.ServiceName}
			bySvc[rev.ServiceName] = sum
			order = append(order, rev.ServiceName)
		}
		sum.TotalRevisions++
		if rev.Status == RevisionStatusActive && sum.ActiveRevision == nil {
			cp := rev
			sum.ActiveRevision = &cp
		}
		if rev.Status == RevisionStatusPending {
			sum.PendingCount++
			if sum.LatestPending == nil {
				cp := rev
				sum.LatestPending = &cp
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	snapRows, err := db.QueryContext(ctx, `SELECT service_name, render_digest FROM delivery_k8s_applied_snapshots WHERE env_id=$1`, envID)
	if err == nil {
		defer snapRows.Close()
		for snapRows.Next() {
			var svc, dig string
			if snapRows.Scan(&svc, &dig) == nil {
				if sum, ok := bySvc[svc]; ok {
					sum.LastRenderDigest = dig
				}
			}
		}
		_ = snapRows.Err()
	}

	out := make([]EnvServiceManifestSummary, 0, len(order))
	for _, svc := range order {
		out = append(out, *bySvc[svc])
	}
	return out, nil
}

// ListServiceRevisions returns all manifest revisions for (envID, serviceName), newest first.
func ListServiceRevisions(ctx context.Context, db *sql.DB, envID, serviceName string) ([]ManifestRevision, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+manifestRevisionCols+`
FROM delivery_k8s_manifest_revisions
WHERE env_id=$1 AND service_name=$2
ORDER BY revision DESC`, envID, serviceName)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ManifestRevision{}
	for rows.Next() {
		rev, serr := scanManifestRevision(rows)
		if serr != nil {
			return nil, serr
		}
		out = append(out, rev)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// GetActiveRevision returns the currently adopted active manifest revision for (envID, serviceName).
func GetActiveRevision(ctx context.Context, db *sql.DB, envID, serviceName string) (ManifestRevision, bool, error) {
	rev, err := scanManifestRevision(db.QueryRowContext(ctx, `SELECT `+manifestRevisionCols+`
FROM delivery_k8s_manifest_revisions
WHERE env_id=$1 AND service_name=$2 AND status='active'
LIMIT 1`, envID, serviceName))
	if errors.Is(err, sql.ErrNoRows) {
		return ManifestRevision{}, false, nil
	}
	if err != nil {
		return ManifestRevision{}, false, err
	}
	return rev, true, nil
}

// LockActiveRevisionsTx pins the adopted revisions while a workflow
// binds its execution. A pending proposal never replaces the active one.
func LockActiveRevisionsTx(ctx context.Context, tx *sql.Tx, envID string, services []string) (map[string]ManifestRevision, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+manifestRevisionCols+`
 FROM delivery_k8s_manifest_revisions
 WHERE env_id=$1 AND service_name=ANY($2) AND status='active'
 ORDER BY service_name FOR SHARE`, envID, pq.Array(services))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	active := make(map[string]ManifestRevision, len(services))
	for rows.Next() {
		revision, err := scanManifestRevision(rows)
		if err != nil {
			return nil, err
		}
		active[revision.ServiceName] = revision
	}
	return active, rows.Err()
}

// GetRevisionByID loads one manifest revision by ID ensuring it belongs to envID (and optional serviceName).
func GetRevisionByID(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, envID, serviceName, revisionID string) (ManifestRevision, error) {
	q := `SELECT ` + manifestRevisionCols + ` FROM delivery_k8s_manifest_revisions WHERE id=$1 AND env_id=$2`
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

// CountPendingProposals returns the number of unhandled 'pending' manifest proposals for (envID, serviceName).
func CountPendingProposals(ctx context.Context, db *sql.DB, envID, serviceName string) (int, error) {
	var cnt int
	err := db.QueryRowContext(ctx, `SELECT count(*) FROM delivery_k8s_manifest_revisions
WHERE env_id=$1 AND service_name=$2 AND status='pending'`, envID, serviceName).Scan(&cnt)
	return cnt, err
}

// CreateManualRevision validates content against the 12-kind namespace-scoped whitelist and
// persists a new active manifest revision, superseding the previous active revision.
func CreateManualRevision(ctx context.Context, db *sql.DB, envID, serviceName, content, summary, actorID string) (ManifestRevision, error) {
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
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return ManifestRevision{}, err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "k8s_manifest:"+envID+":"+serviceName); err != nil {
		return ManifestRevision{}, err
	}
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
	var maxRev int
	if err = tx.QueryRowContext(ctx, `SELECT coalesce(max(revision), 0) FROM delivery_k8s_manifest_revisions WHERE env_id=$1 AND service_name=$2`, envID, serviceName).Scan(&maxRev); err != nil {
		return ManifestRevision{}, err
	}

	if _, err := tx.ExecContext(ctx, `UPDATE delivery_k8s_manifest_revisions
 SET status='superseded' WHERE env_id=$1 AND service_name=$2 AND status='active'`, envID, serviceName); err != nil {
		return ManifestRevision{}, err
	}

	id := store.UID()
	nextRev := maxRev + 1
	if strings.TrimSpace(summary) == "" {
		summary = fmt.Sprintf("手工保存容器清单修订 R%d", nextRev)
	}
	rev, err := scanManifestRevision(tx.QueryRowContext(ctx, `INSERT INTO delivery_k8s_manifest_revisions(
 id, env_id, service_name, revision, status, content, content_sha256, source_kind, summary, created_by, decided_by, decided_at
) VALUES($1,$2,$3,$4,'active',$5,$6,'manual',$7,$8,$8,now())
RETURNING `+manifestRevisionCols,
		id, envID, serviceName, nextRev, content, digest, strings.TrimSpace(summary), actorID))
	if err != nil {
		return ManifestRevision{}, err
	}
	if err := tx.Commit(); err != nil {
		return ManifestRevision{}, err
	}
	return rev, nil
}

// ProposeInitialManifests runs after a successful site save. A site edit
// must never revive an ignored proposal or replace an existing revision.
func ProposeInitialManifests(ctx context.Context, db *sql.DB, envID, product, versionID string, services []string, actorID string) error {
	files, err := version.SitePlanManifests(ctx, db, envID, product, versionID, services)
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
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return ManifestRevision{}, false, err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "k8s_manifest:"+envID+":"+serviceName); err != nil {
		return ManifestRevision{}, false, err
	}
	// The first-save check belongs under the same service lock as insertion.
	// A retry of the same version also respects prior ignore/supersede
	// decisions. A new version can still propose previously ignored content.
	existing, err := scanManifestRevision(tx.QueryRowContext(ctx, `SELECT `+manifestRevisionCols+`
FROM delivery_k8s_manifest_revisions
WHERE env_id=$1 AND service_name=$2 AND ($4 OR (content_sha256=$3
 AND (status IN ('active','pending') OR (source_version_id<>'' AND source_version_id=$5))))
ORDER BY revision DESC LIMIT 1`, envID, serviceName, digest, initial, versionID))
	if err == nil {
		return existing, false, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return ManifestRevision{}, false, err
	}

	var maxRev int
	if err := tx.QueryRowContext(ctx, `SELECT coalesce(max(revision), 0) FROM delivery_k8s_manifest_revisions WHERE env_id=$1 AND service_name=$2`, envID, serviceName).Scan(&maxRev); err != nil {
		return ManifestRevision{}, false, err
	}
	nextRev := maxRev + 1
	id := store.UID()
	summary := fmt.Sprintf("产品版本 %s 基线容器清单提议（待环境确认）", versionStr)
	rev, err := scanManifestRevision(tx.QueryRowContext(ctx, `INSERT INTO delivery_k8s_manifest_revisions(
 id, env_id, service_name, revision, status, content, content_sha256, source_kind, source_version_id, source_version, summary, created_by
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
	if pv.Scope == version.ScopeEnvLocal {
		if pv.EnvID == "" || (envID != "" && envID != pv.EnvID) {
			return errors.New("环境版本与目标环境不匹配")
		}
		envID = pv.EnvID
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
	files, err := version.SitePlanManifests(ctx, db, envID, pv.Product, pv.ID, planned)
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
	rows, err := db.QueryContext(ctx, `SELECT service_name,env_id FROM (
 SELECT service_name,env_id FROM delivery_site_service_bindings WHERE product=$1 AND service_name=ANY($2::text[])
 UNION
 SELECT r.service_name,r.env_id FROM delivery_k8s_manifest_revisions r
  LEFT JOIN delivery_product_versions v ON v.id=r.source_version_id
  WHERE r.service_name=ANY($2::text[]) AND (r.source_version_id='' OR v.product=$1)
) t WHERE ($3='' OR env_id=$3) AND env_id<>'' ORDER BY service_name,env_id`, product, pq.Array(services), envID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	targets := make(map[string][]string)
	for rows.Next() {
		var service, target string
		if err := rows.Scan(&service, &target); err != nil {
			return nil, err
		}
		targets[service] = append(targets[service], target)
	}
	return targets, rows.Err()
}

// AdoptRevision activates a pending or historical container manifest revision for (envID, serviceName),
// superseding any previous active revision.
func AdoptRevision(ctx context.Context, db *sql.DB, envID, serviceName, revisionID, actorID string) (ManifestRevision, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return ManifestRevision{}, err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "k8s_manifest:"+envID+":"+serviceName); err != nil {
		return ManifestRevision{}, err
	}
	target, err := scanManifestRevision(tx.QueryRowContext(ctx, `SELECT `+manifestRevisionCols+`
FROM delivery_k8s_manifest_revisions WHERE id=$1 AND env_id=$2 AND service_name=$3 FOR UPDATE`,
		revisionID, envID, serviceName))
	if err != nil {
		return ManifestRevision{}, err
	}
	if _, err := ValidateManifestYAML([]byte(target.Content)); err != nil {
		return ManifestRevision{}, err
	}
	if target.Status == RevisionStatusActive {
		_ = tx.Commit()
		return target, nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE delivery_k8s_manifest_revisions
 SET status='superseded' WHERE env_id=$1 AND service_name=$2 AND status='active' AND id<>$3`,
		envID, serviceName, revisionID); err != nil {
		return ManifestRevision{}, err
	}
	updated, err := scanManifestRevision(tx.QueryRowContext(ctx, `UPDATE delivery_k8s_manifest_revisions
 SET status='active', decided_by=$4, decided_at=now()
 WHERE id=$1 AND env_id=$2 AND service_name=$3
 RETURNING `+manifestRevisionCols,
		revisionID, envID, serviceName, actorID))
	if err != nil {
		return ManifestRevision{}, err
	}
	if err := tx.Commit(); err != nil {
		return ManifestRevision{}, err
	}
	return updated, nil
}

// IgnoreProposal marks a 'pending' container manifest proposal as 'ignored' without changing the active revision.
func IgnoreProposal(ctx context.Context, db *sql.DB, envID, serviceName, revisionID, actorID string) (ManifestRevision, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return ManifestRevision{}, err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "k8s_manifest:"+envID+":"+serviceName); err != nil {
		return ManifestRevision{}, err
	}
	target, err := scanManifestRevision(tx.QueryRowContext(ctx, `SELECT `+manifestRevisionCols+`
FROM delivery_k8s_manifest_revisions WHERE id=$1 AND env_id=$2 AND service_name=$3 FOR UPDATE`,
		revisionID, envID, serviceName))
	if err != nil {
		return ManifestRevision{}, err
	}
	if target.Status != RevisionStatusPending {
		return ManifestRevision{}, httpx.Rejection("只能忽略处于待确认状态的容器清单提议")
	}
	updated, err := scanManifestRevision(tx.QueryRowContext(ctx, `UPDATE delivery_k8s_manifest_revisions
 SET status='`+RevisionStatusIgnored+`', decided_by=$4, decided_at=now()
 WHERE id=$1 AND env_id=$2 AND service_name=$3
 RETURNING `+manifestRevisionCols,
		revisionID, envID, serviceName, actorID))
	if err != nil {
		return ManifestRevision{}, err
	}
	if err := tx.Commit(); err != nil {
		return ManifestRevision{}, err
	}
	return updated, nil
}

// SaveAppliedSnapshot persists the last-known-good rendered Kubernetes objects for (envID, serviceName).
func SaveAppliedSnapshot(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, snap AppliedSnapshot) error {
	if db == nil || strings.TrimSpace(snap.EnvID) == "" || strings.TrimSpace(snap.ServiceName) == "" {
		return errors.New("容器应用快照缺少数据库、环境或服务")
	}
	rawDocs, err := json.Marshal(snap.RenderedDocs)
	if err != nil {
		return err
	}
	result, err := db.ExecContext(ctx, `INSERT INTO delivery_k8s_applied_snapshots(
 env_id, service_name, revision_id, render_digest, namespace, rendered_docs, applied_run_id, updated_at
) VALUES($1,$2,$3,$4,$5,$6::jsonb,$7,now())
ON CONFLICT(env_id, service_name) DO UPDATE SET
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

// LoadAppliedSnapshot loads the last-known-good rendered Kubernetes objects for (envID, serviceName).
func LoadAppliedSnapshot(ctx context.Context, db *sql.DB, envID, serviceName string) (AppliedSnapshot, bool, error) {
	if db == nil {
		return AppliedSnapshot{}, false, nil
	}
	var snap AppliedSnapshot
	var rawDocs []byte
	err := db.QueryRowContext(ctx, `SELECT env_id, service_name, revision_id, render_digest, namespace, rendered_docs, applied_run_id, updated_at
FROM delivery_k8s_applied_snapshots WHERE env_id=$1 AND service_name=$2`, envID, serviceName).Scan(
		&snap.EnvID, &snap.ServiceName, &snap.RevisionID, &snap.RenderDigest, &snap.Namespace, &rawDocs, &snap.AppliedRunID, &snap.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return AppliedSnapshot{}, false, nil
	}
	if err != nil {
		return AppliedSnapshot{}, false, err
	}
	if err := json.Unmarshal(rawDocs, &snap.RenderedDocs); err != nil {
		return AppliedSnapshot{}, false, fmt.Errorf("解析容器应用快照失败: %w", err)
	}
	if len(snap.RenderedDocs) == 0 {
		return AppliedSnapshot{}, false, errors.New("容器应用快照缺少渲染对象")
	}
	snap.UpdatedAt = snap.UpdatedAt.UTC()
	return snap, true, nil
}
