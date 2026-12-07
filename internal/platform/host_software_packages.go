package platform

import (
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
	"time"

	"hiops/internal/agentproto"
)

const archiveTransferTimeout = 30 * time.Minute

func (s *Server) hostSoftwareDirectory(project string, create bool) (string, error) {
	root := s.options.SoftwarePackageRoot
	if root == "" || !filepath.IsAbs(root) || filepath.Clean(root) != root || root == "/" {
		return "", errors.New("未登记软件包存储目录")
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil || resolved != root {
		return "", errors.New("软件包存储目录不可访问")
	}
	stat, err := os.Stat(root)
	if err != nil || !stat.IsDir() || stat.Mode().Perm()&0022 != 0 {
		return "", errors.New("软件包存储目录权限无效")
	}
	directory := filepath.Join(root, releaseHash([]byte(project)))
	if create {
		if err = os.Mkdir(directory, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
	stat, err = os.Lstat(directory)
	if err != nil {
		return "", err
	}
	if !stat.IsDir() || stat.Mode().Perm()&0077 != 0 {
		return "", errors.New("环境软件包目录无效")
	}
	return directory, nil
}

func (s *Server) uploadHostSoftwareArchive(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.project(w, r, "operator"); !ok {
		return
	}
	sha := r.PathValue("sha512")
	mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if !agentproto.SoftwareDigest.MatchString(sha) || (mt != "application/gzip" && mt != "application/octet-stream") {
		fail(w, 400, "请提供软件包二进制内容及官方 SHA-512")
		return
	}
	if r.ContentLength > agentproto.MaxSoftwareArchive {
		fail(w, 413, "软件包超过 1 GiB")
		return
	}
	directory, err := s.hostSoftwareDirectory(r.PathValue("project"), true)
	if err != nil {
		fail(w, 503, "本环境的软件包存储目录不可用")
		return
	}
	temp, err := os.CreateTemp(directory, ".upload-")
	if err != nil {
		internalError(w, err)
		return
	}
	defer func() { temp.Close(); os.Remove(temp.Name()) }()
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(time.Now().Add(archiveTransferTimeout))
	_ = controller.SetWriteDeadline(time.Now().Add(archiveTransferTimeout))
	reader := http.MaxBytesReader(w, r.Body, agentproto.MaxSoftwareArchive)
	digest := sha512.New()
	n, err := io.Copy(io.MultiWriter(temp, digest), reader)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			fail(w, 413, "软件包超过 1 GiB")
		} else {
			fail(w, 400, "未完整接收软件包")
		}
		return
	}
	if n == 0 || hex.EncodeToString(digest.Sum(nil)) != sha {
		fail(w, 422, "软件包与给定 SHA-512 不一致")
		return
	}
	if err = temp.Chmod(0400); err == nil {
		err = temp.Sync()
	}
	if err != nil {
		internalError(w, err)
		return
	}
	if err = temp.Close(); err != nil {
		internalError(w, err)
		return
	}
	// Recheck membership at the durable publication boundary after streaming.
	if _, ok := s.project(w, r, "operator"); !ok {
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
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sha512": sha, "size": n})
}

func (s *Server) downloadHostSoftwareArchive(w http.ResponseWriter, r *http.Request) {
	lease := r.Header.Get("X-Lease-Token")
	if len(lease) != 64 {
		respondReleaseError(w, releaseConflict("租约无效"))
		return
	}
	ctx := r.Context()
	tx, agent, err := s.releaseAgentTransaction(ctx, r)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	defer tx.Rollback()
	// Read only the small immutable manifest owned by this live release lease.
	const query = `SELECT a.body,rel.artifact_sha256 FROM relay_release_tasks t JOIN relay_releases rel ON rel.id=t.release_id
 JOIN artifacts a ON a.id=rel.artifact_id AND a.project_id=rel.project_id
 WHERE t.id=$1 AND t.node_id=$2 AND rel.project_id=$3 AND rel.environment=$4 AND rel.package_format='elasticsearch-tar'
 AND t.status='running' AND t.lease_hash=$5 AND t.lease_until>clock_timestamp() AND NOT rel.cancel_requested AND octet_length(a.body)<=4096`
	var raw []byte
	var expected string
	err = tx.QueryRowContext(ctx, query, r.PathValue("task"), agent.ID, agent.Project, agent.Environment, releaseHash([]byte(lease))).Scan(&raw, &expected)
	if errors.Is(err, sql.ErrNoRows) {
		respondReleaseError(w, releaseConflict("安装任务不可领取或租约已失效"))
		return
	}
	if err != nil {
		internalError(w, err)
		return
	}
	manifest, err := agentproto.ParseSoftwareManifest(raw)
	if err != nil || releaseHash(raw) != expected {
		fail(w, 409, "安装清单与作业快照不符")
		return
	}
	if err = tx.Commit(); err != nil {
		internalError(w, err)
		return
	}
	dir, err := s.hostSoftwareDirectory(agent.Project, false)
	if errors.Is(err, os.ErrNotExist) {
		fail(w, 404, "本环境尚未上传所需的软件包")
		return
	}
	if err != nil {
		fail(w, 503, "本环境的软件包存储目录不可用")
		return
	}
	filePath := filepath.Join(dir, manifest.SHA512+".tar.gz")
	info, err := os.Lstat(filePath)
	if errors.Is(err, os.ErrNotExist) {
		fail(w, 404, "本环境尚未上传所需的软件包")
		return
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > agentproto.MaxSoftwareArchive {
		fail(w, 409, "已存软件包无效")
		return
	}
	file, err := os.Open(filePath)
	if err != nil {
		internalError(w, err)
		return
	}
	defer file.Close()
	actual, err := file.Stat()
	if err != nil || !os.SameFile(info, actual) {
		fail(w, 409, "软件包已变更")
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(archiveTransferTimeout))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, file)
}
