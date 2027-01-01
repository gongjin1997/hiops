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
	"strings"
	"time"

	"hiops/internal/artifact"
	"hiops/internal/audit"
	"hiops/internal/delivery/version"
	"hiops/internal/deploy/kubeyaml"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

const (
	RevisionStatusActive     = "active"
	RevisionStatusPending    = "pending"
	RevisionStatusSuperseded = "superseded"
	RevisionStatusIgnored    = "ignored"

	AnnotationProduct = "hiops.io/product"
	LabelManagedBy    = "app.kubernetes.io/managed-by"
	LabelEnv          = "hiops.io/env"
	LabelService      = "hiops.io/service"
	LabelRevision     = "hiops.io/revision"
)

// RenderOptions controls platform-side container manifest rendering (P5-20 #4 / B24).
type RenderOptions struct {
	Product          string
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
	substituted, missing := version.ExpandParams(string(rawYAML), opts.Params)
	if len(missing) > 0 {
		return RenderedBundle{}, fmt.Errorf("容器清单引用了未定义或为空的参数：%s", strings.Join(missing, "、"))
	}
	bundle, err := renderSubstituted(substituted, opts)
	if err != nil && version.ParamPlaceholder.Match(rawYAML) {
		// Parser diagnostics can quote the expanded input. Plan issues
		// and execution records may only contain the parameter names.
		return RenderedBundle{}, errors.New("代入参数后容器清单无效，请核对参数值、YAML 格式与资源类型")
	}
	return bundle, err
}

func renderSubstituted(substituted string, opts RenderOptions) (RenderedBundle, error) {
	docs, err := kubeyaml.Parse([]byte(substituted))
	if err != nil {
		return RenderedBundle{}, err
	}
	ns := strings.TrimSpace(opts.Namespace)
	if ns == "" {
		ns = "default"
	}

	if !kubeyaml.ValidNamespace(ns) {
		return RenderedBundle{}, errors.New("容器清单的命名空间无效")
	}
	seen := make(map[string]bool, len(docs))
	images := indexImages(opts)
	var rewrittenImages []string
	for _, doc := range docs {
		kind, _ := doc["kind"].(string)
		kind = strings.TrimSpace(kind)
		meta, _ := doc["metadata"].(map[string]any)
		docNS, _ := meta["namespace"].(string)
		if strings.TrimSpace(docNS) == "" {
			docNS = ns
			meta["namespace"] = docNS
		}
		name, _ := meta["name"].(string)
		key := docKey(kind, docNS, name)
		if seen[key] {
			return RenderedBundle{}, fmt.Errorf("容器清单重复定义对象 %s", key)
		}
		seen[key] = true
		for _, field := range []string{"uid", "resourceVersion", "generation", "managedFields", "creationTimestamp"} {
			delete(meta, field)
		}
		delete(doc, "status")
		if opts.Product != "" {
			annotations, _ := meta["annotations"].(map[string]any)
			if annotations == nil {
				annotations = map[string]any{}
				meta["annotations"] = annotations
			}
			annotations[AnnotationProduct] = opts.Product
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

	renderDigest, err := digestJSON(docs)
	if err != nil {
		return RenderedBundle{}, err
	}
	return RenderedBundle{
		Namespace:       ns,
		Docs:            docs,
		RenderDigest:    renderDigest,
		RewrittenImages: rewrittenImages,
		images:          images,
	}, nil
}

func digestJSON(value any) (string, error) {
	canonical, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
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
	Product           string `json:"product" label:"产品" required:"true"`
	ID                string `json:"id" label:"修订编号"`
	EnvID             string `json:"envId" label:"环境编号"`
	ServiceName       string `json:"serviceName" label:"服务名称"`
	Revision          int    `json:"revision" label:"修订序号"`
	Status            string `json:"status" label:"状态" enum:"active,pending,superseded,ignored"`
	Content           string `json:"-"`
	fileID, fileScope string
	Size              int64      `json:"sizeBytes" label:"原始清单字节数"`
	ContentSHA256     string     `json:"contentSha256" label:"内容摘要"`
	SourceKind        string     `json:"sourceKind" label:"来源类型"`
	SourceVersionID   string     `json:"sourceVersionId" label:"来源版本编号" required:"true"`
	SourceVersion     string     `json:"sourceVersion" label:"来源版本号" required:"true"`
	Summary           string     `json:"summary,omitempty" label:"变更说明"`
	CreatedBy         string     `json:"createdBy,omitempty" label:"创建人"`
	DecidedBy         string     `json:"decidedBy,omitempty" label:"确认人"`
	DecidedAt         *time.Time `json:"decidedAt,omitempty" label:"确认时间"`
	CreatedAt         time.Time  `json:"createdAt" label:"创建时间"`
}

// 服务目录只提供选服务时需要的信息。历史只列元数据，查看时单独读取脱敏正文。
type EnvServiceManifestSummary struct {
	Product      string `json:"product" label:"产品" required:"true"`
	ServiceName  string `json:"serviceName" label:"服务名称" required:"true"`
	ActiveID     string `json:"activeId,omitempty" label:"生效修订编号"`
	ActiveNumber int    `json:"activeNumber,omitempty" label:"生效修订序号"`
	PendingCount int    `json:"pendingCount" label:"待确认提议数" required:"true"`
}

type ManifestServiceList struct {
	Items []EnvServiceManifestSummary `json:"items" label:"容器服务清单" required:"true"`
}

type ManifestRevisionList struct {
	Items []ManifestRevision `json:"items" label:"清单修订" required:"true"`
}

// AppliedSnapshot stores the last successfully applied rendered objects for (env, product, service).
type AppliedSnapshot struct {
	Product      string           `json:"product"`
	EnvID        string           `json:"envId"`
	ServiceName  string           `json:"serviceName"`
	RevisionID   string           `json:"revisionId"`
	RenderDigest string           `json:"renderDigest"`
	Namespace    string           `json:"namespace"`
	RenderedDocs []map[string]any `json:"renderedDocs"`
	AppliedRunID string           `json:"appliedRunId"`
	UpdatedAt    time.Time        `json:"updatedAt"`
}

func scanManifestRevision(scanner interface{ Scan(...any) error }) (ManifestRevision, error) {
	var r ManifestRevision
	var decidedAt sql.NullTime
	if err := scanner.Scan(
		&r.ID, &r.EnvID, &r.Product, &r.ServiceName, &r.Revision, &r.Status,
		&r.fileID, &r.fileScope, &r.Size, &r.ContentSHA256, &r.SourceKind, &r.SourceVersionID, &r.SourceVersion,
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

const manifestRevisionCols = `id, environment_id, product, service_name, revision, status, file_id, file_scope,
 (SELECT size_bytes FROM artifact_files f WHERE f.id=file_id AND f.published_at IS NOT NULL),
 (SELECT sha256 FROM artifact_files f WHERE f.id=file_id),
 source_kind, source_version_id, (SELECT v.version FROM delivery_product_versions v WHERE v.id=source_version_id), summary, created_by, decided_by, decided_at, created_at`

// 同一环境、产品、服务最多一份生效修订（唯一索引）。仅剩历史修订的服务也可进入详情。
func ListEnvManifests(ctx context.Context, db *sql.DB, envID string) ([]EnvServiceManifestSummary, error) {
	return store.Rows(ctx, db, func(row *sql.Rows, item *EnvServiceManifestSummary) error {
		return row.Scan(&item.Product, &item.ServiceName, &item.ActiveID, &item.ActiveNumber, &item.PendingCount)
	}, `SELECT product,service_name,
       COALESCE(max(id) FILTER (WHERE status='active'),''),
       COALESCE(max(revision) FILTER (WHERE status='active'),0),
       count(*) FILTER (WHERE status='pending')
    FROM delivery_k8s_manifest_revisions WHERE environment_id=$1
    GROUP BY product, service_name ORDER BY product,service_name`, envID)
}

// ListServiceRevisions returns all manifest revisions for (envID, product, serviceName), newest first.
func ListServiceRevisions(ctx context.Context, db *sql.DB, envID, product, serviceName string) ([]ManifestRevision, error) {
	return store.Rows(ctx, db, func(rows *sql.Rows, item *ManifestRevision) error {
		var err error
		*item, err = scanManifestRevision(rows)
		return err
	}, `SELECT `+manifestRevisionCols+`
FROM delivery_k8s_manifest_revisions
WHERE environment_id=$1 AND product=$2 AND service_name=$3
ORDER BY revision DESC`, envID, product, serviceName)
}

// GetRevisionByID 只有环境、产品和服务全部一致时才能使用修订。
func GetRevisionByID(ctx context.Context, db artifact.Queryer, envID, product, serviceName, revisionID, key string) (ManifestRevision, error) {
	r, err := scanManifestRevision(db.QueryRowContext(ctx, `SELECT `+manifestRevisionCols+` FROM delivery_k8s_manifest_revisions WHERE id=$1 AND environment_id=$2 AND product=$3 AND service_name=$4`, revisionID, envID, product, serviceName))
	if err == nil {
		r.Content, err = version.ManifestText(ctx, db, key, r.fileScope, r.fileID, r.ContentSHA256)
	}
	return r, err
}

func beginRevisionWrite(ctx context.Context, db *sql.DB, envID, product, service string) (*sql.Tx, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	if err := lockServices(ctx, tx, envID, product, []string{service}); err != nil {
		tx.Rollback()
		return nil, err
	}
	return tx, nil
}

func manifestAudit(envID string, actor httpx.Actor, action, target string, detail map[string]any) audit.Event {
	return audit.Event{ProjectID: envID, ActorType: "user", ActorID: actor.ID, ActorName: cmp.Or(strings.TrimSpace(actor.Name), actor.Username),
		Action: action, ResourceType: "k8s_manifest", ResourceID: target, Detail: detail}
}

func commitRevision(ctx context.Context, tx *sql.Tx, rev ManifestRevision, actor httpx.Actor, action string) (ManifestRevision, error) {
	detail := map[string]any{"product": rev.Product, "serviceName": rev.ServiceName, "revision": rev.Revision}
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

// 首个修订来自产品提议。修改时锁住同一服务，按界面开始编辑的修订核对产品来源。
func (a API) saveRevision(ctx context.Context, env, product, service string, req SaveManifestRevisionRequest, actor httpx.Actor) (ManifestRevision, error) {
	o := artifact.Owner{Env: env, Actor: actor.ID, Purpose: artifact.ContainerManifest}
	upload, err := a.storage().OpenUpload(ctx, o, req.UploadID)
	if err != nil {
		return ManifestRevision{}, err
	}
	raw, err := upload.Text()
	if errors.Is(err, artifact.ErrInvalid) {
		return ManifestRevision{}, errManifestContent
	}
	if err != nil {
		return ManifestRevision{}, err
	}
	docs, err := version.ParseContainerManifest(raw)
	if err != nil || containsSecretMask(docs) {
		return ManifestRevision{}, errManifestContent
	}
	digest := upload.SHA256
	tx, err := beginRevisionWrite(ctx, a.DB, env, product, service)
	if err != nil {
		return ManifestRevision{}, err
	}
	defer tx.Rollback()
	var base ManifestRevision
	var next int
	err = tx.QueryRowContext(ctx, `SELECT id,revision,status,(SELECT sha256 FROM artifact_files WHERE id=file_id),source_version_id,
 (SELECT max(revision)+1 FROM delivery_k8s_manifest_revisions WHERE environment_id=$1 AND product=$3 AND service_name=$2)
 FROM delivery_k8s_manifest_revisions
 WHERE environment_id=$1 AND product=$3 AND service_name=$2 AND status IN ('active','pending')
 ORDER BY (status='active') DESC,revision DESC LIMIT 1 FOR UPDATE`, env, service, product).Scan(
		&base.ID, &base.Revision, &base.Status, &base.ContentSHA256, &base.SourceVersionID, &next)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && base.ID != req.BaseRevisionID) {
		return ManifestRevision{}, errRevisionChanged
	}
	if err != nil {
		return ManifestRevision{}, err
	}
	var present int
	err = tx.QueryRowContext(ctx, `SELECT 1 `+containerCatalog+` AND v.id=$4 FOR SHARE OF v,s`, env, service, product, base.SourceVersionID).Scan(&present)
	if errors.Is(err, sql.ErrNoRows) {
		return ManifestRevision{}, errManifestService
	}
	if err != nil {
		return ManifestRevision{}, err
	}
	if digest == base.ContentSHA256 {
		return ManifestRevision{}, errRevisionSame
	}
	if _, err := artifact.Publish(ctx, tx, o, upload.ID); err != nil {
		return ManifestRevision{}, err
	}
	// 修改首份提议时同时结束该提议，原文从未在本环境生效。
	if err := store.RequireOne(tx.ExecContext(ctx, `UPDATE delivery_k8s_manifest_revisions
 SET status=CASE WHEN status='pending' THEN 'ignored' ELSE 'superseded' END,
     decided_by=CASE WHEN status='pending' THEN $2 ELSE decided_by END,
     decided_at=CASE WHEN status='pending' THEN now() ELSE decided_at END
 WHERE id=$1`, base.ID, actor.ID)); err != nil {
		return ManifestRevision{}, err
	}
	rev, err := scanManifestRevision(tx.QueryRowContext(ctx, `INSERT INTO delivery_k8s_manifest_revisions(
 id,environment_id,service_name,revision,status,file_id,source_kind,source_version_id,product,summary,created_by,decided_by,decided_at
) VALUES($1,$2,$3,$4,'active',$5,'manual',$6,$7,$8,$9,$9,now())
RETURNING `+manifestRevisionCols, store.UID(), env, service, next, upload.ID, base.SourceVersionID, product, fmt.Sprintf("基于 R%d 修改", base.Revision), actor.ID))
	if err != nil {
		return ManifestRevision{}, err
	}
	return commitRevision(ctx, tx, rev, actor, "k8s.manifest.save")
}

var (
	errRevisionChanged    = errors.New("清单修订已变化或不存在，请重新核对当前清单")
	errRevisionSame       = errors.New("清单内容没有改变")
	errRevisionMissing    = errors.New("容器清单修订不存在")
	errRevisionNotPending = errors.New("只能忽略处于待确认状态的容器清单提议")
)

// DecideRevision 在同一把服务锁内决定修订状态并记录审计。采用历史修订也要重新校验内容。
func DecideRevision(ctx context.Context, db *sql.DB, envID, product, serviceName, revisionID, status string, actor httpx.Actor, key string) (ManifestRevision, error) {
	tx, err := beginRevisionWrite(ctx, db, envID, product, serviceName)
	if err != nil {
		return ManifestRevision{}, err
	}
	defer tx.Rollback()
	target, err := scanManifestRevision(tx.QueryRowContext(ctx, `SELECT `+manifestRevisionCols+`
 FROM delivery_k8s_manifest_revisions WHERE id=$1 AND environment_id=$2 AND product=$3 AND service_name=$4 FOR UPDATE`, revisionID, envID, product, serviceName))
	if errors.Is(err, sql.ErrNoRows) {
		return ManifestRevision{}, errRevisionMissing
	}
	if err != nil {
		return ManifestRevision{}, err
	}
	var action string
	switch status {
	case RevisionStatusActive:
		raw, err := version.ManifestText(ctx, tx, key, target.fileScope, target.fileID, target.ContentSHA256)
		if err != nil {
			return ManifestRevision{}, err
		}
		if _, err := version.ParseContainerManifest(raw); err != nil {
			return ManifestRevision{}, errManifestContent
		}
		action = "k8s.manifest.adopt"
		if target.Status == RevisionStatusActive {
			return commitRevision(ctx, tx, target, actor, action)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE delivery_k8s_manifest_revisions SET status='superseded'
 WHERE environment_id=$1 AND product=$2 AND service_name=$3 AND status='active'`, envID, product, serviceName); err != nil {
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

// SaveAppliedSnapshot persists the last-known-good rendered Kubernetes objects for (envID, product, serviceName).
func SaveAppliedSnapshot(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, snap AppliedSnapshot) error {
	if db == nil || strings.TrimSpace(snap.EnvID) == "" || strings.TrimSpace(snap.Product) == "" || strings.TrimSpace(snap.ServiceName) == "" {
		return errors.New("容器应用快照缺少数据库、环境、产品或服务")
	}
	if err := kubeyaml.Validate(snap.RenderedDocs); err != nil {
		return err
	}
	rawDocs, err := json.Marshal(snap.RenderedDocs)
	if err != nil {
		return err
	}
	result, err := db.ExecContext(ctx, `INSERT INTO delivery_k8s_applied_snapshots(
 environment_id, product, service_name, revision_id, render_digest, namespace, rendered_docs, applied_run_id, updated_at
) VALUES($1,$2,$3,$4,$5,$6,$7::jsonb,$8,now())
ON CONFLICT(environment_id, product, service_name) DO UPDATE SET
 revision_id=excluded.revision_id,
 render_digest=excluded.render_digest,
 namespace=excluded.namespace,
 rendered_docs=excluded.rendered_docs,
 applied_run_id=excluded.applied_run_id,
 updated_at=now()`,
		snap.EnvID, snap.Product, snap.ServiceName, snap.RevisionID, snap.RenderDigest, snap.Namespace, string(rawDocs), snap.AppliedRunID)
	return store.RequireOne(result, err)
}

// 漂移检查与回滚读取同一份已应用快照。空对象、缺失标识或错误类型不能视作没有变更。
func appliedSnapshots(ctx context.Context, db *sql.DB, envID, product, service string) ([]AppliedSnapshot, error) {
	return store.Rows(ctx, db, func(rows *sql.Rows, snap *AppliedSnapshot) error {
		var raw []byte
		if err := rows.Scan(&snap.EnvID, &snap.Product, &snap.ServiceName, &snap.RevisionID, &snap.RenderDigest, &snap.Namespace, &raw, &snap.AppliedRunID, &snap.UpdatedAt); err != nil {
			return err
		}
		if err := decodeObjects(raw, &snap.RenderedDocs); err != nil {
			return fmt.Errorf("解析容器应用快照失败: %w", err)
		}
		snap.UpdatedAt = snap.UpdatedAt.UTC()
		return kubeyaml.Validate(snap.RenderedDocs)
	}, `SELECT environment_id,product,service_name,revision_id,render_digest,namespace,rendered_docs,applied_run_id,updated_at
 FROM delivery_k8s_applied_snapshots WHERE environment_id=$1 AND ($2='' OR product=$2) AND ($3='' OR service_name=$3) ORDER BY product,service_name`, envID, product, service)
}

// LoadAppliedSnapshot loads the last-known-good rendered Kubernetes objects for (envID, product, serviceName).
func LoadAppliedSnapshot(ctx context.Context, db *sql.DB, envID, product, serviceName string) (AppliedSnapshot, bool, error) {
	if db == nil || product == "" || serviceName == "" {
		return AppliedSnapshot{}, false, nil
	}
	items, err := appliedSnapshots(ctx, db, envID, product, serviceName)
	if err != nil || len(items) == 0 {
		return AppliedSnapshot{}, false, err
	}
	return items[0], true, nil
}
