package ops

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"

	"hiops/internal/agentproto"
	"hiops/internal/artifact"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/ops/scriptread"
)

const scriptBase = "/environments/{environment}/ops/scripts"
const scriptContent = scriptBase + "/{scriptId}/content"

func init() {
	openapi.RegisterFragment(openapi.Fragment{Name: "script_files", Operations: map[string]openapi.OperationOverride{
		"GET " + scriptContent: {SuccessMediaTypes: []string{"application/octet-stream"}, QueryParameters: []map[string]any{{
			"name": "revision", "in": "query", "required": true, "description": "所选脚本登记修订号", "schema": map[string]any{"type": "integer", "minimum": 1},
		}}},
	}})
}

func scriptOwner(env, actor string) artifact.Owner {
	return artifact.Owner{Env: env, Actor: actor, Purpose: "script"}
}

func (a ScriptRegistryAPI) fileRoutes(m *http.ServeMux) {
	files := artifact.Store{DB: a.Ops.DB, Key: a.Ops.CredentialKey}
	files.RegisterUploads(m, a.Routes, scriptBase, perm.PermOpsScriptWrite, func(w http.ResponseWriter, r *http.Request) (artifact.Owner, bool) {
		actor, ok := a.ProjectAuth(w, r, perm.LevelOperate)
		return scriptOwner(r.PathValue("environment"), actor.ID), ok
	})
	httpx.RegisterAPI(m, a.Routes, httpx.RouteSpec{Method: "GET", Pattern: scriptContent, Permission: perm.PermOpsRecordRead, Scope: httpx.ScopeEnvironment, Tag: "ops", Summary: "读取指定修订的脚本文本"}, a.scriptContent)
}

func (a ScriptRegistryAPI) scriptContent(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.ProjectAuth(w, r, perm.LevelRead); !ok {
		return
	}
	ctx := r.Context()
	rev, err := strconv.ParseInt(r.URL.Query().Get("revision"), 10, 64)
	if err != nil || rev < 1 {
		httpx.FailField(w, "revision", "请选择脚本登记修订号")
		return
	}
	tx, ok := a.begin(w, r, true)
	if !ok {
		return
	}
	row, err := GetScriptTx(ctx, tx, r.PathValue("environment"), r.PathValue("scriptId"))
	_ = tx.Rollback()
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	if row.Revision != rev || row.DigestMismatch {
		httpx.Fail(w, 409, "脚本登记已变化，请刷新后重新核对")
		return
	}
	reader, err := row.Source.Open(ctx, a.Ops.DB, a.Ops.CredentialKey)
	if err != nil {
		artifact.RespondError(w, err)
		return
	}
	ext := ".sh"
	if agentproto.CanonicalScriptType(row.Type) == "python" {
		ext = ".py"
	}
	reader.Serve(w, r, row.Name+ext)
}

// An agent can read a digest only while that exact content is registered in
// its environment. Recheck both identities before the next block, without
// holding a database lock while reading MinIO or writing to a slow client.
func (s *Service) scriptRegistryFile(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	digest := r.PathValue("digest")
	if !agentproto.ValidScriptDigest(digest) {
		http.NotFound(w, r)
		return
	}
	var src scriptread.File
	check := func(_ context.Context) error {
		tx, node, err := s.basicAgentTx(r)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		var current scriptread.File
		err = tx.QueryRowContext(ctx, `SELECT file_id,file_scope,file_digest,size_bytes FROM ops_script_sources
         WHERE environment_id=$1 AND script_status='approved' AND lower(sha256)=$2
         AND file_digest=$2 AND text_nonblank AND registry_revision>0 AND lower(type) IN ('shell','sh','python','python3')
         ORDER BY id LIMIT 1`, node.project, digest).Scan(&current.ID, &current.Scope, &current.Digest, &current.Size)
		if errors.Is(err, sql.ErrNoRows) {
			return &httpx.ReleaseError{Status: 404, Message: "脚本未登记或已停用"}
		}
		if err != nil {
			return err
		}
		if src.ID == "" {
			src = current
		}
		if src != current {
			return &httpx.ReleaseError{Status: 409, Message: "脚本登记已变化"}
		}
		return nil
	}
	if err := check(ctx); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	reader, err := src.Open(ctx, s.DB, s.CredentialKey)
	if err != nil {
		artifact.RespondError(w, err)
		return
	}
	reader.BeforeBlock = check
	reader.Serve(w, r, "")
}
