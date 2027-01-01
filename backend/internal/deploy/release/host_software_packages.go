package release

import (
	"context"
	"database/sql"
	"errors"
	"mime"
	"net/http"

	"hiops/internal/artifact"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

type SoftwareArchiveReceipt struct {
	SHA512 string `json:"sha512" label:"清单中的 SHA-512"`
	Size   int64  `json:"size" label:"归档字节数"`
}

func softwareManifest(ctx context.Context, q artifact.Queryer, env, id string) (digest, archive string, err error) {
	err = q.QueryRowContext(ctx, `SELECT f.sha256,f.archive_sha512 FROM software_artifacts a JOIN artifact_files f ON f.id=a.file_id
 WHERE a.environment_id=$1 AND a.id=$2 AND f.published_at IS NOT NULL`, env, id).Scan(&digest, &archive)
	return
}

func (s *Service) uploadHostSoftwareArchive(w http.ResponseWriter, r *http.Request) {
	o, ok := s.uploadOwner(w, r)
	if !ok {
		return
	}
	ctx, id := r.Context(), r.PathValue("artifact")
	_, sha, err := softwareManifest(ctx, s.DB, o.Env, id)
	if err != nil {
		httpx.ReadOneError(w, r, err, "当前环境中找不到指定的制品")
		return
	}
	if sha == "" {
		httpx.Fail(w, 422, "请选择有效的 Elasticsearch 安装清单")
		return
	}
	var ref artifact.UploadReference
	if r.Method == http.MethodPost {
		if !httpx.DecodeLimit(w, r, &ref, 1024) {
			return
		}
	} else {
		mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if mt != "application/gzip" && mt != "application/octet-stream" {
			httpx.Fail(w, 400, "请上传 gzip 或二进制格式的软件包")
			return
		}
		artifact.StreamBody(w, r)
		staged, err := s.storage().Stage(ctx, o, r.Body)
		if err != nil {
			artifact.RespondError(w, err)
			return
		}
		defer s.storage().Discard(ctx, o, staged.ID)
		ref.UploadID = staged.ID
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if err = httpx.AuthorizeChange(ctx, tx, o.Env, o.Actor, perm.LevelOperate); err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	file, err := artifact.Publish(ctx, tx, o, ref.UploadID)
	if err != nil {
		artifact.RespondError(w, err)
		return
	}
	if file.Size == 0 || file.SHA512 != sha {
		httpx.Fail(w, 422, "软件包与安装清单中的 SHA-512 不一致")
		return
	}
	// The manifest of a package may be shared by several releases. Every
	// upload with the same verified digest resolves to one environment entry.
	if _, err = tx.ExecContext(ctx, `UPDATE artifact_files SET retired_at=now() WHERE id=(
 SELECT file_id FROM software_archives WHERE environment_id=$1 AND sha512=$2)`, o.Env, sha); err == nil {
		err = store.RequireOne(tx.ExecContext(ctx, `INSERT INTO software_archives(environment_id,sha512,file_id) VALUES($1,$2,$3)
 ON CONFLICT(environment_id,sha512) DO UPDATE SET file_id=excluded.file_id`, o.Env, sha, file.ID))
	}
	if err == nil {
		err = catalogFinish(ctx, tx, o.Env, o.Actor, "artifact.archive", id)
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, SoftwareArchiveReceipt{SHA512: sha, Size: file.Size})
}

func (s *Service) downloadHostSoftwareArchive(w http.ResponseWriter, r *http.Request) {
	lease := r.Header.Get("X-Lease-Token")
	if len(lease) != 64 {
		httpx.RespondReleaseError(w, httpx.ReleaseConflict("租约无效"))
		return
	}
	ctx := r.Context()
	tx, agent, err := s.ReleaseAgentTransaction(ctx, r)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer tx.Rollback()
	const query = `SELECT r.artifact_sha256,f.sha256,f.archive_sha512,coalesce(p.file_id,'')
 FROM release_tasks t JOIN release_records r ON r.id=t.release_id
 JOIN software_artifacts a ON a.environment_id=r.environment_id AND a.id=r.artifact_id
 JOIN artifact_files f ON f.id=a.file_id
 LEFT JOIN software_archives p ON p.environment_id=a.environment_id AND p.sha512=f.archive_sha512
 WHERE t.id=$1 AND t.node_id=$2 AND r.environment_id=$3 AND r.package_format='elasticsearch-tar'
 AND t.status='running' AND t.lease_hash=$4 AND t.lease_until>clock_timestamp() AND NOT r.cancel_requested`
	var expected, digest, sha, fileID string
	err = tx.QueryRowContext(ctx, query, r.PathValue("task"), agent.ID, agent.Project, store.TokenDigest(lease)).Scan(&expected, &digest, &sha, &fileID)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.RespondReleaseError(w, httpx.ReleaseConflict("安装任务不可领取或租约已失效"))
		return
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if digest != expected || sha == "" {
		httpx.Fail(w, 409, "安装清单与作业快照不符")
		return
	}
	if fileID == "" {
		httpx.Fail(w, 404, "本环境尚未上传所需的软件包")
		return
	}
	file, err := artifact.Open(ctx, s.DB, s.CredentialKey, agent.Project, fileID)
	if err != nil {
		artifact.RespondError(w, err)
		return
	}
	if file.SHA512 != sha || file.Size < 1 {
		httpx.Fail(w, 409, "已存软件包无效")
		return
	}
	w.Header().Set("Content-Type", "application/gzip")
	file.Serve(w, r, "")
}
