package kitting

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"hiops/internal/audit"
	"hiops/internal/delivery/kitting/catalog"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
)

// ImageAPI only accepts the identifiers of an existing, resolved archive.
// The registry and the source are always resolved in the selected environment.
type ImageAPI struct {
	Open        func(context.Context, string) (*sql.DB, wire.Options, error)
	ProjectAuth func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool)
}

type ArchiveImagePublication struct {
	EnvID      string `json:"envId" label:"环境编号"`
	ProjectID  string `json:"projectId" label:"归档工程编号"`
	VersionID  string `json:"versionId" label:"制品版本编号"`
	ItemID     string `json:"itemId" label:"制品条目编号"`
	Status     string `json:"status" label:"投递状态" enum:"ready,queued,running,succeeded,failed,unknown"`
	ArtifactID string `json:"artifactId,omitempty" label:"已登记的镜像制品编号"`
}

func (a ImageAPI) RegisterRoutes(m *http.ServeMux, routes *httpx.RouteRegistry) {
	const path = "/environments/{project}/delivery/archive-projects/{archive}/versions/{version}/images/{item}/publication"
	spec := httpx.RouteSpec{Method: "GET", Pattern: path, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Permission: perm.PermDeliveryProjectRead, Tag: "delivery", OperationID: "getArchiveImagePublication",
		Summary: "查看归档工程镜像条目的投递回执", Response: ArchiveImagePublication{}}
	httpx.RegisterAPI(m, routes, "", spec, a.serve)
	spec.Method, spec.Permission, spec.OperationID = "POST", perm.PermDeliveryProjectExecute, "publishArchiveImage"
	spec.Summary = "按归档工程登记的源和仓库投递镜像"
	spec.NoRequestBody, spec.Idempotent, spec.AsyncAccepted = true, true, true
	httpx.RegisterAPI(m, routes, "", spec, a.serve)
}

func (a ImageAPI) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	write := r.Method == http.MethodPost
	role := "viewer"
	if write {
		role = "operator"
	}
	actor, ok := a.ProjectAuth(w, r, role)
	if !ok {
		return
	}
	if write && r.ContentLength != 0 {
		httpx.Fail(w, 400, "投递只接受已登记的制品编号")
		return
	}
	out := ArchiveImagePublication{EnvID: r.PathValue("project"), ProjectID: r.PathValue("archive"), VersionID: r.PathValue("version"), ItemID: r.PathValue("item")}
	if !catalog.KittingID.MatchString(out.ProjectID) || !catalog.KittingID.MatchString(out.VersionID) || !catalog.KittingID.MatchString(out.ItemID) {
		httpx.Fail(w, 404, "找不到归档工程镜像条目")
		return
	}
	db, opts, err := a.Open(r.Context(), out.EnvID)
	if err != nil || db == nil {
		httpx.InternalError(w, errors.New("环境制品存储不可用"))
		return
	}
	tx, err := db.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: !write})
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if write {
		err = out.lockForPublication(r.Context(), tx, actor.ID)
	}
	if err == nil {
		err = out.load(r.Context(), tx)
	}
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, 404, "找不到归档工程镜像条目")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	code := http.StatusOK
	if write {
		code = http.StatusAccepted
		if out.Status == "unknown" {
			httpx.Fail(w, 409, "镜像回执与当前登记不一致，请先核对条目")
			return
		}
		if out.Status == "ready" || out.Status == "failed" {
			in := wire.Object{"versionId": out.VersionID, "data": []any{wire.Object{"id": out.ItemID}}}
			if _, err = queueKittingImages(tx, r, in, opts); err != nil {
				var invalid wire.RuleArgumentError
				if errors.As(err, &invalid) {
					httpx.Fail(w, 422, "请核对原镜像归档、制品源和登记仓库")
					return
				}
				httpx.InternalError(w, err)
				return
			}
			if err = out.load(r.Context(), tx); err != nil {
				httpx.InternalError(w, err)
				return
			}
			if out.Status != "queued" {
				httpx.Fail(w, 409, "投递状态已变化，请重新查询")
				return
			}
			if err = audit.RecordEnv(r.Context(), tx, audit.Event{ProjectID: out.EnvID, ActorType: actor.SubjectType, ActorID: actor.ID, ActorName: actor.Username,
				Action: "delivery.archive.image.publish", ResourceType: "archive.image", ResourceID: out.ItemID, Outcome: "success",
				Detail: map[string]any{"projectId": out.ProjectID, "versionId": out.VersionID, "status": out.Status}}); err != nil {
				httpx.InternalError(w, err)
				return
			}
		}
	}
	if err = tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, code, out)
}

// Lock in the same order as the catalog publisher. A receipt is only final
// when the worker committed the matching software artifact in this schema.
func (p *ArchiveImagePublication) lockForPublication(ctx context.Context, tx *sql.Tx, actor string) error {
	// Read the receipt in a new statement after any competing writer commits.
	var ok bool
	if err := tx.QueryRowContext(ctx, `SELECT true FROM delivery_package_versions v JOIN delivery_package_items i ON i.version_id=v.id
 JOIN delivery_projects d ON d.id=v.metadata->>'projectId'
 WHERE d.id=$1 AND v.id=$2 AND i.id=$3 FOR UPDATE OF v,i,d`, p.ProjectID, p.VersionID, p.ItemID).Scan(&ok); err != nil {
		return err
	}
	var admin bool
	if err := tx.QueryRowContext(ctx, `SELECT u.is_admin FROM iam_users u JOIN env_environments e ON e.id=$2
 JOIN env_storages s ON s.environment_id=e.id AND s.namespace=current_schema()
 WHERE u.id=$1 AND u.account_status='active' AND NOT e.maintenance_readonly FOR SHARE OF u,e,s`, actor, p.EnvID).Scan(&admin); err != nil {
		return err
	}
	if !admin {
		if err := tx.QueryRowContext(ctx, `SELECT true FROM iam_memberships WHERE project_id=$1 AND user_id=$2 FOR SHARE`, p.EnvID, actor).Scan(&ok); err != nil {
			return err
		}
	}
	decision, err := iam.Evaluate(ctx, tx, iam.AuthzRequest{SubjectID: actor, EnvID: p.EnvID, ScopeType: perm.ScopeEnvironment, Permission: perm.PermDeliveryProjectExecute})
	if err == nil && !decision.Allowed {
		return sql.ErrNoRows
	}
	return err
}

func (p *ArchiveImagePublication) load(ctx context.Context, tx *sql.Tx) error {
	const query = `SELECT coalesce(i.metadata->>'iscurrpackexist',''),
  EXISTS(SELECT FROM delivery_package_works w WHERE w.item=i.id AND w.field='iscurrpackexist' AND w.kind='image'),
  EXISTS(SELECT FROM software_artifacts a WHERE a.id='kit:'||i.id AND a.project_id=d.id AND a.storage_kind='registry'
   AND a.storage_location=i.metadata->>'currpath' AND a.metadata->>'kittingVersionId'=v.id
   AND a.metadata->>'kittingItemId'=i.id AND a.metadata->>'workKind'='image')
 FROM delivery_projects d JOIN delivery_package_versions v ON v.metadata->>'projectId'=d.id
 JOIN delivery_package_items i ON i.version_id=v.id
 WHERE d.id=$1 AND v.id=$2 AND i.id=$3 AND i.metadata->>'type'='docker-image'
 AND EXISTS (SELECT FROM env_storages WHERE environment_id=$4 AND namespace=current_schema())`
	var state string
	var active, receipt bool
	if err := tx.QueryRowContext(ctx, query, p.ProjectID, p.VersionID, p.ItemID, p.EnvID).Scan(&state, &active, &receipt); err != nil {
		return err
	}
	p.Status = "unknown"
	switch {
	case active && state == "3":
		p.Status = "queued"
	case active && state == "2":
		p.Status = "running"
	case !active && state == "1" && receipt:
		p.Status = "succeeded"
		p.ArtifactID = "kit:" + p.ItemID
	case !active && state == "0":
		p.Status = "failed"
	case !active && state == "":
		p.Status = "ready"
	}
	return nil
}
