package k8s

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/environment"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/keyring"
)

// The environment catalog shows ready platform versions plus this
// environment's local versions. A binding alone is not a catalog entry.
const containerCatalog = `FROM delivery_version_services s
 JOIN delivery_product_versions v ON v.id=s.version_id
 WHERE (v.scope='platform' OR (v.scope='env_local' AND v.env_id=$1))
 AND v.status='ready' AND s.service_name=$2 AND s.deploy_mode='container'
 AND EXISTS (SELECT 1 FROM env_environments WHERE id=$1)`

var (
	errManifestService = errors.New("请选择当前环境服务目录中的容器服务")
	errManifestContent = errors.New("请检查清单格式和资源种类，并重新填写已脱敏的 Secret 值")
	namespacePattern   = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
)

type ManifestPreviewRequest struct {
	RevisionID string `json:"revisionId" label:"清单修订编号" required:"true"`
	VersionID  string `json:"versionId" label:"产品版本编号" required:"true"`
	ParamsRef  string `json:"paramsRef,omitempty" label:"工程参数引用" desc:"缺省或 current 使用当前参数，也可指定同环境、同产品的参数快照编号"`
	Namespace  string `json:"namespace,omitempty" label:"命名空间" maxLength:"63"`
}

type ManifestPreview struct {
	Objects         []ManifestPreviewObject  `json:"objects" label:"渲染对象" required:"true"`
	EffectiveSpec   map[string]string        `json:"effectiveSpec" label:"生效规格" required:"true"`
	RenderDigest    string                   `json:"renderDigest" label:"渲染摘要" required:"true"`
	RedactedContent string                   `json:"redactedContent" label:"脱敏清单" required:"true"`
	Warnings        []ManifestPreviewWarning `json:"warnings" label:"渲染警告" required:"true"`
}

type ManifestPreviewObject struct {
	Kind      string   `json:"kind" label:"资源种类" required:"true"`
	Name      string   `json:"name" label:"资源名称" required:"true"`
	Namespace string   `json:"namespace" label:"命名空间" required:"true"`
	Replicas  *int     `json:"replicas,omitempty" label:"副本数"`
	Images    []string `json:"images" label:"镜像" required:"true"`
}

type ManifestPreviewWarning struct {
	Code        string `json:"code" label:"警告代码" required:"true"`
	Message     string `json:"message" label:"警告信息" required:"true"`
	ObjectIndex int    `json:"objectIndex" label:"对象下标" required:"true" minimum:"0"`
	ImageIndex  int    `json:"imageIndex" label:"镜像下标" required:"true" minimum:"0"`
}

type missingParameter struct {
	Name   string `json:"name"`
	Line   int    `json:"line"`
	Column int    `json:"column"`
}

// Report every occurrence, counting Unicode characters rather than bytes.
func missingParameters(raw string, params map[string]string) []missingParameter {
	var missing []missingParameter
	for i, line := range strings.Split(raw, "\n") {
		last, col := 0, 1
		for _, m := range manifestParamPlaceholderRe.FindAllStringSubmatchIndex(line, -1) {
			key := line[m[2]:m[3]]
			if value, ok := params[key]; ok && strings.TrimSpace(value) != "" {
				continue
			}
			col += utf8.RuneCountInString(line[last:m[0]])
			last = m[0]
			missing = append(missing, missingParameter{key, i + 1, col})
		}
	}
	return missing
}

func (a API) handlePreview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := a.ProjectAuth(w, r, "viewer")
	if !ok {
		return
	}
	ctx, env, svc := r.Context(), r.PathValue("project"), strings.TrimSpace(r.PathValue("service"))
	for _, p := range []string{perm.PermDeliveryProjectRead, perm.PermDeliveryParamRead} {
		d, err := iam.Evaluate(ctx, a.DB, iam.AuthzRequest{SubjectID: actor.ID, Permission: p, ScopeType: perm.ScopeEnvironment, EnvID: env})
		if err != nil {
			httpx.Fail(w, 500, "无法核实预览权限")
			return
		}
		if !d.Allowed {
			httpx.Fail(w, 403, "预览需要交付工程和工程参数读取权限")
			return
		}
	}
	var in ManifestPreviewRequest
	if !httpx.DecodeLimit(w, r, &in, 16<<10) {
		return
	}
	in.RevisionID = strings.TrimSpace(in.RevisionID)
	in.VersionID = strings.TrimSpace(in.VersionID)
	in.ParamsRef = strings.TrimSpace(in.ParamsRef)
	in.Namespace = strings.TrimSpace(in.Namespace)
	var fields httpx.FieldErrors
	if svc == "" {
		fields.Add("service", errManifestService.Error())
	}
	if in.RevisionID == "" {
		fields.Add("revisionId", "请选择已保存的清单修订")
	}
	if in.VersionID == "" {
		fields.Add("versionId", "请选择产品版本")
	}
	if in.Namespace != "" && (len(in.Namespace) > 63 || !namespacePattern.MatchString(in.Namespace)) {
		fields.Add("namespace", "请填写有效的命名空间")
	}
	if fields.Any() {
		httpx.FailFields(w, fields.List())
		return
	}

	rev, opts, masked, err := a.previewInputs(ctx, env, svc, in)
	if err != nil {
		if errors.Is(err, errManifestService) {
			httpx.FailField(w, "service", errManifestService.Error())
			return
		}
		if fe, ok := httpx.AsFieldErrors(err); ok {
			httpx.FailFields(w, fe.List())
			return
		}
		// Database, decryption and YAML errors can contain portions of the source.
		httpx.Fail(w, 500, "读取清单预览所需的配置失败")
		return
	}
	if missing := missingParameters(rev.Content, opts.Params); len(missing) > 0 {
		seen := make(map[string]bool)
		for _, m := range missing {
			if !seen[m.Name] {
				fields.Add("paramsRef", "缺少工程参数 "+m.Name)
				seen[m.Name] = true
			}
		}
		httpx.FailCode(w, 422, httpx.ErrCodeValidationFailed, "请补全清单引用的工程参数", map[string]any{"fields": fields.List(), "missingParameters": missing})
		return
	}
	out, err := previewManifest(rev.Content, opts, masked)
	if err != nil {
		httpx.FailField(w, "revisionId", "清单无法渲染，请检查修订内容与工程参数")
		return
	}
	httpx.WriteJSON(w, 200, out)
}

func previewError(field, message string) error {
	var fields httpx.FieldErrors
	fields.Add(field, message)
	return &fields
}

func (a API) previewInputs(ctx context.Context, env, svc string, in ManifestPreviewRequest) (ManifestRevision, RenderOptions, map[string]string, error) {
	var rev ManifestRevision
	opts := RenderOptions{EnvID: env, ServiceName: svc, RevisionID: in.RevisionID, Namespace: in.Namespace}
	// ResolveK8sCluster only reads the registered integration and registry.
	// Resolve before acquiring the transaction's connection, even for a one-slot pool.
	cluster, registered, err := environment.ResolveK8sCluster(ctx, a.DB, a.CredentialKey, env)
	if err != nil {
		return rev, opts, nil, err
	}
	if !registered {
		return rev, opts, nil, previewError("cluster", "当前环境尚未配置已启用的容器集群")
	}
	if opts.Namespace == "" {
		opts.Namespace = cluster.Namespace
	}
	opts.RegistryHost = cluster.ImageRegistryHost

	tx, err := a.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return rev, opts, nil, err
	}
	defer tx.Rollback()
	rev, err = GetRevisionByID(ctx, tx, env, svc, in.RevisionID)
	if errors.Is(err, sql.ErrNoRows) {
		return rev, opts, nil, previewError("revisionId", "请选择本环境当前服务的清单修订")
	}
	if err != nil {
		return rev, opts, nil, err
	}
	var product string
	var spec []byte
	err = tx.QueryRowContext(ctx, `SELECT v.product,s.default_replicas,s.default_spec `+containerCatalog+` AND `+previewVersionScope+` AND v.id=$3`, env, svc, in.VersionID).Scan(&product, &opts.Replicas, &spec)
	if errors.Is(err, sql.ErrNoRows) {
		var validService bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 "+containerCatalog+")", env, svc).Scan(&validService); err != nil {
			return rev, opts, nil, err
		}
		if !validService {
			return rev, opts, nil, errManifestService
		}
		return rev, opts, nil, previewError("versionId", "请选择本环境可用且包含此容器服务的产品版本")
	}
	if err != nil {
		return rev, opts, nil, err
	}
	if rev.SourceVersionID != "" {
		var sameProduct bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM delivery_product_versions
  WHERE id=$1 AND product=$2 AND (scope='platform' OR env_id=$3))`, rev.SourceVersionID, product, env).Scan(&sameProduct)
		if err != nil {
			return rev, opts, nil, err
		}
		if !sameProduct {
			return rev, opts, nil, previewError("versionId", "请选择与清单来源相同的产品")
		}
	}
	if err = json.Unmarshal(spec, &opts.Spec); err != nil {
		return rev, opts, nil, err
	}
	// Same precedence as the delivery planner. A nonempty site specification replaces the defaults.
	var planned int
	err = tx.QueryRowContext(ctx, `SELECT replicas,spec FROM delivery_site_service_bindings
 WHERE env_id=$1 AND product=$2 AND service_name=$3`, env, product, svc).Scan(&planned, &spec)
	if err == nil {
		var plan map[string]string
		if err = json.Unmarshal(spec, &plan); err != nil {
			return rev, opts, nil, err
		}
		if planned > 0 {
			opts.Replicas = planned
		}
		if len(plan) > 0 {
			opts.Spec = plan
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return rev, opts, nil, err
	}
	if opts.Replicas <= 0 {
		opts.Replicas = 1
	}
	if opts.Spec == nil {
		opts.Spec = map[string]string{}
	}
	opts.VersionArtifacts, err = loadVersionArtifacts(ctx, tx, in.VersionID)
	if err != nil {
		return rev, opts, nil, err
	}
	var masked map[string]string
	opts.Params, masked, err = a.previewParams(ctx, tx, env, product, svc, in.VersionID, in.ParamsRef)
	return rev, opts, masked, err
}

// The workflow package imports k8s. Keep snapshot reading here scoped by
// the owning project, mirroring the B05 keyring owner and scope precedence.
func (a API) previewParams(ctx context.Context, tx *sql.Tx, env, product, svc, versionID, ref string) (map[string]string, map[string]string, error) {
	var values map[string]string
	var entries []site.ParamSnapshotEntry
	if ref == "" || ref == "current" {
		if a.SiteService == nil {
			return nil, nil, errors.New("现场参数服务不可用")
		}
		var err error
		values, entries, _, err = a.SiteService.LoadParamSnapshotDataTx(ctx, tx, env, product)
		if err != nil {
			return nil, nil, err
		}
		plan, err := version.SitePlanVersionTx(ctx, tx, env, versionID, false)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && plan.Product != product) {
			return nil, nil, previewError("versionId", "请选择本环境当前产品的版本")
		}
		if err != nil {
			return nil, nil, err
		}
		values, entries = site.ResolveParamSnapshot(values, entries, plan.Parameters)
	} else {
		var sealed string
		var redacted []byte
		err := tx.QueryRowContext(ctx, `SELECT s.values_enc,s.redacted_json FROM delivery_v2_param_snapshots s
    JOIN delivery_v2_projects p ON p.id=s.project_id
    WHERE s.id=$1 AND p.env_id=$2 AND p.product=$3`, ref, env, product).Scan(&sealed, &redacted)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil, previewError("paramsRef", "请选择本环境同产品的工程参数快照")
		}
		if err != nil {
			return nil, nil, err
		}
		encoded, ok := strings.CutPrefix(sealed, "sealed:")
		if !ok {
			return nil, nil, previewError("paramsRef", "参数快照不可用，请重新选择")
		}
		data, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return nil, nil, err
		}
		raw, err := keyring.OpenCredential(a.CredentialKey, "delivery_param_snapshot:"+ref, data)
		if err != nil {
			return nil, nil, err
		}
		if err = json.Unmarshal([]byte(raw), &values); err != nil {
			return nil, nil, err
		}
		if err = json.Unmarshal(redacted, &entries); err != nil {
			return nil, nil, err
		}
		if err := site.MaskSnapshotParamsTx(ctx, tx, env, product, []string{versionID}, nil, entries); err != nil {
			return nil, nil, err
		}
	}
	// Treat missing sensitivity metadata in historical snapshots as sensitive.
	public := make(map[string]bool)
	for _, entry := range entries {
		k := entry.Scope + "|" + entry.ServiceName + "|" + entry.Key
		public[k] = !entry.Sensitive && entry.Value == values[k]
	}
	plain, masked := map[string]string{}, map[string]string{}
	for _, prefix := range []string{"environment||", "service|" + svc + "|"} {
		for k, v := range values {
			key, ok := strings.CutPrefix(k, prefix)
			if !ok {
				continue
			}
			plain[key] = v
			masked[key] = secretMask
			if public[k] {
				masked[key] = v
			}
		}
	}
	return plain, masked, nil
}
