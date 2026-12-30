package release

import (
	"context"
	"crypto/sha512"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"

	"hiops/internal/agentproto"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

// errNoPackageRoot means software.package_root is not configured at all.
var errNoPackageRoot = errors.New("未登记软件包存储目录")

// packageRoot returns the validated software.package_root directory.
func (s *Service) packageRoot() (string, error) {
	root := s.SoftwarePackageRoot
	if root == "" {
		return "", errNoPackageRoot
	}
	if !filepath.IsAbs(root) || filepath.Clean(root) != root || root == "/" {
		return "", errors.New("软件包存储目录无效")
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil || resolved != root {
		return "", errors.New("软件包存储目录不可访问")
	}
	stat, err := os.Stat(root)
	if err != nil || !stat.IsDir() || stat.Mode().Perm()&0022 != 0 {
		return "", errors.New("软件包存储目录权限无效")
	}
	return root, nil
}

// privateDirectory returns parent/name as an owner-only directory, creating it when asked.
func privateDirectory(parent, name string, create bool) (string, error) {
	directory := filepath.Join(parent, name)
	if create {
		if err := os.Mkdir(directory, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
	stat, err := os.Lstat(directory)
	if err != nil {
		return "", err
	}
	if !stat.IsDir() || stat.Mode().Perm()&0077 != 0 {
		return "", errors.New("环境软件包目录无效")
	}
	return directory, nil
}

// HostSoftwareDirectory resolves the environment directory under the configured package root.
func (s *Service) HostSoftwareDirectory(project string, create bool) (string, error) {
	root, err := s.packageRoot()
	if err != nil {
		return "", err
	}
	return privateDirectory(root, store.SHA256Hex([]byte(project)), create)
}

type SoftwareArchiveReceipt struct {
	SHA512 string `json:"sha512" label:"清单中的 SHA-512"`
	Size   int64  `json:"size" label:"归档字节数"`
}

// 上传和节点领取都从环境内的同一制品读取安装清单。只取清单大小的内容。
func readSoftwareManifest(ctx context.Context, tx *sql.Tx, env, id string, expected *string) (agentproto.SoftwareManifest, error) {
	var kind, location, digest string
	var size int64
	var raw []byte
	err := store.InEnvironment(ctx, tx, env, func() error {
		return tx.QueryRowContext(ctx, `SELECT storage_kind, storage_location, digest, size_bytes,
 CASE WHEN size_bytes <= $3 THEN body END FROM software_artifacts WHERE id=$1 AND environment_id=$2`,
			id, env, agentproto.MaxSoftwareManifest).Scan(&kind, &location, &digest, &size, &raw)
	})
	if err != nil {
		return agentproto.SoftwareManifest{}, err
	}
	if size > agentproto.MaxSoftwareManifest || (expected != nil && *expected != digest) {
		return agentproto.SoftwareManifest{}, agentproto.ErrSoftwareManifest
	}
	if kind == "local" {
		raw, err = readArtifactHeader(location, size)
		if err != nil {
			return agentproto.SoftwareManifest{}, err
		}
	}
	if store.SHA256Hex(raw) != digest {
		return agentproto.SoftwareManifest{}, agentproto.ErrSoftwareManifest
	}
	return agentproto.ParseSoftwareManifest(raw)
}

func (s *Service) uploadHostSoftwareArchive(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, perm.LevelOperate); !ok {
		return
	}
	mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mt != "application/gzip" && mt != "application/octet-stream" {
		httpx.Fail(w, 400, "请上传 gzip 或二进制格式的软件包")
		return
	}
	if r.ContentLength > agentproto.MaxSoftwareArchive {
		httpx.Fail(w, 413, "软件包超过 1 GiB")
		return
	}
	ctx, env := r.Context(), r.PathValue("environment")
	var manifest agentproto.SoftwareManifest
	err := store.ReadSnapshot(ctx, s.DB, func(tx *sql.Tx) error {
		var err error
		manifest, err = readSoftwareManifest(ctx, tx, env, r.PathValue("artifact"), nil)
		return err
	})
	switch {
	case errors.Is(err, sql.ErrNoRows):
		httpx.Fail(w, 404, "当前环境中找不到指定的制品")
		return
	case errors.Is(err, agentproto.ErrSoftwareManifest):
		httpx.Fail(w, 422, "请选择有效的 Elasticsearch 安装清单")
		return
	case err != nil:
		httpx.InternalError(w, err)
		return
	}
	sha := manifest.SHA512
	directory, err := s.HostSoftwareDirectory(env, true)
	if err != nil {
		httpx.Fail(w, 503, "本环境的软件包存储目录不可用")
		return
	}
	temp, err := os.CreateTemp(directory, ".upload-")
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer func() { temp.Close(); os.Remove(temp.Name()) }()
	httpx.AllowLongTransfer(w)
	reader := http.MaxBytesReader(w, r.Body, agentproto.MaxSoftwareArchive)
	digest := sha512.New()
	n, err := io.Copy(io.MultiWriter(temp, digest), reader)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			httpx.Fail(w, 413, "软件包超过 1 GiB")
		} else {
			httpx.Fail(w, 400, "未完整接收软件包")
		}
		return
	}
	if n == 0 || hex.EncodeToString(digest.Sum(nil)) != sha {
		httpx.Fail(w, 422, "软件包与安装清单中的 SHA-512 不一致")
		return
	}
	if err = temp.Chmod(0400); err == nil {
		err = temp.Sync()
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err = temp.Close(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	// Recheck membership at the durable publication boundary after streaming.
	if _, ok := s.ProjectAuth(w, r, perm.LevelOperate); !ok {
		return
	}
	final := filepath.Join(directory, sha+".tar.gz")
	// All writers have verified the same content. Rename also repairs a
	// copy damaged on disk after its original admission.
	err = os.Rename(temp.Name(), final)
	if err == nil {
		var dir *os.File
		dir, err = os.Open(directory)
		if err == nil {
			err = dir.Sync()
			dir.Close()
		}
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, SoftwareArchiveReceipt{SHA512: sha, Size: n})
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
	// Read only the small immutable manifest owned by this live release lease.
	const query = `SELECT rel.artifact_id,rel.artifact_sha256 FROM release_tasks t JOIN release_records rel ON rel.id=t.release_id
 WHERE t.id=$1 AND t.node_id=$2 AND rel.environment_id=$3 AND rel.package_format='elasticsearch-tar'
 AND t.status='running' AND t.lease_hash=$4 AND t.lease_until>clock_timestamp() AND NOT rel.cancel_requested`
	var artifactID, expected string
	err = tx.QueryRowContext(ctx, query, r.PathValue("task"), agent.ID, agent.Project, store.TokenDigest(lease)).Scan(&artifactID, &expected)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.RespondReleaseError(w, httpx.ReleaseConflict("安装任务不可领取或租约已失效"))
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	manifest, err := readSoftwareManifest(ctx, tx, agent.Project, artifactID, &expected)
	if errors.Is(err, agentproto.ErrSoftwareManifest) {
		httpx.Fail(w, 409, "安装清单与作业快照不符")
		return
	}
	if errors.Is(err, sql.ErrNoRows) {
		httpx.RespondReleaseError(w, httpx.ReleaseConflict("安装任务不可领取或租约已失效"))
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err = tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	dir, err := s.HostSoftwareDirectory(agent.Project, false)
	if errors.Is(err, os.ErrNotExist) {
		httpx.Fail(w, 404, "本环境尚未上传所需的软件包")
		return
	}
	if err != nil {
		httpx.Fail(w, 503, "本环境的软件包存储目录不可用")
		return
	}
	filePath := filepath.Join(dir, manifest.SHA512+".tar.gz")
	info, err := os.Lstat(filePath)
	if errors.Is(err, os.ErrNotExist) {
		httpx.Fail(w, 404, "本环境尚未上传所需的软件包")
		return
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > agentproto.MaxSoftwareArchive {
		httpx.Fail(w, 409, "已存软件包无效")
		return
	}
	file, err := os.Open(filePath)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer file.Close()
	actual, err := file.Stat()
	if err != nil || !os.SameFile(info, actual) {
		httpx.Fail(w, 409, "软件包已变更")
		return
	}
	httpx.AllowLongTransfer(w)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, file)
}
