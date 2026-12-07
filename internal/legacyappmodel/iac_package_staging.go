package legacyappmodel

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

const iacPackageStagingFamily = "iac_package_staging"

func packageStagingID(job document) string {
	return resourceNetworkID(iacPackageStagingFamily, job.string("project"), job.string("appid"), job.string("id"))
}
func savePackageStaging(ctx context.Context, tx *sql.Tx, cloud *CloudRuntime, job document) error {
	fileID, err := packageStagingIdentity(cloud.catalog.SaltFileRoot, job.string("packageFile"))
	if err != nil {
		return err
	}
	scriptID, err := packageStagingIdentity(cloud.catalog.SaltScriptRoot, job.string("scriptFile"))
	if err != nil {
		return err
	}
	key := packageStagingID(job)
	return saveDocument(ctx, tx, iacPackageStagingFamily, key, document{"appId": job["appid"], "jobId": job["id"], "environment": job["project"], "actor": job["createdBy"],
		"fileID": fileID, "scriptID": scriptID, "fileRoot": cloud.catalog.SaltFileRoot, "scriptRoot": cloud.catalog.SaltScriptRoot, "file": job["packageFile"], "script": job["scriptFile"], "fileSHA": job["packageSHA256"], "scriptSHA": job["scriptSHA256"]})
}

// The dev/inode pair and modification time identify the staged file
// independently of its bytes, including a same-content replacement.
func packageFileIdentity(info os.FileInfo) string {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() {
		return ""
	}
	return strconv.FormatUint(uint64(stat.Dev), 16) + "/" + strconv.FormatUint(stat.Ino, 16) + "/" + strconv.FormatInt(info.ModTime().UnixNano(), 16)
}
func packageStagingIdentity(directory, name string) (string, error) {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return "", err
	}
	defer root.Close()
	info, err := root.Lstat(name)
	if err != nil {
		return "", err
	}
	id := packageFileIdentity(info)
	if id == "" {
		return "", modelError("无法核对已暂存的部署文件身份")
	}
	return id, nil
}
func packageFileMatches(root *os.Root, name, expected string) (bool, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, nil
	}
	f, err := root.Open(name)
	if err != nil {
		return false, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return false, err
	}
	if !os.SameFile(info, opened) {
		return false, nil
	}
	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(f, info.Size()+1))
	if err != nil {
		return false, err
	}
	return n == info.Size() && hex.EncodeToString(hash.Sum(nil)) == expected, nil
}
func (c *CloudRuntime) stagedPackageBytesMatch(job document) bool {
	if name := job.string("packageFile"); !validCloudComputeID(name) || !strings.HasPrefix(name, "job-"+job.string("id")+"-") {
		return false
	}
	root, err := os.OpenRoot(c.catalog.SaltFileRoot)
	if err != nil {
		return false
	}
	defer root.Close()
	ok, err := packageFileMatches(root, job.string("packageFile"), job.string("packageSHA256"))
	return ok && err == nil
}

// Only the two files created at admission can be unlinked. Cleanup after a
// restart uses their accepted directories and digests, independently of
// whether the package store, execution gateway or operator still exists.
func removeStagedPackageItem(directory, name, digest, identity string) (bool, error) {
	if !filepath.IsAbs(directory) || filepath.Clean(directory) != directory || !validCloudComputeID(name) || len(digest) != 64 {
		return false, nil
	}
	root, err := os.OpenRoot(directory)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	defer root.Close()
	info, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if identity == "" || packageFileIdentity(info) != identity {
		return false, nil
	}
	same, err := packageFileMatches(root, name, digest)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil || !same {
		return false, err
	}
	last, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil || packageFileIdentity(last) != identity {
		return false, err
	}
	err = root.Remove(name)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	return err == nil, err
}

func (s service) cleanManagedPackageFiles(ctx context.Context, job document) error {
	key, app := packageStagingID(job), job.string("appid")
	var raw []byte
	err := s.db.QueryRowContext(ctx, `SELECT payload FROM liveops_deployment_doc WHERE family=$1 AND id=$2 AND payload->>'appId'=$3`, iacPackageStagingFamily, key, app).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	entry, err := decodeDocument(raw)
	if err != nil {
		return err
	}
	id := job.string("id")
	if entry.string("environment") != job.string("project") || entry.string("actor") != job.string("createdBy") || entry.string("jobId") != id || !validCloudComputeID(id) ||
		entry.string("script") != "package-"+id+".sh" || entry.string("file") != job.string("packageFile") || !strings.HasPrefix(entry.string("file"), "job-"+id+"-") ||
		entry.string("fileSHA") != job.string("packageSHA256") || entry.string("scriptSHA") != job.string("scriptSHA256") {
		return nil
	}
	fileDone, err := removeStagedPackageItem(entry.string("fileRoot"), entry.string("file"), entry.string("fileSHA"), entry.string("fileID"))
	if err != nil {
		return err
	}
	scriptDone, err := removeStagedPackageItem(entry.string("scriptRoot"), entry.string("script"), entry.string("scriptSHA"), entry.string("scriptID"))
	if err != nil {
		return err
	}
	state := "review"
	if fileDone && scriptDone {
		state = "removed"
	}
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	current, err := s.currentPackageJob(ctx, tx, job)
	if err != nil || current == nil || current.string("hostRegistrationState") != "released" || current.string("packageFilesState") != "cleanup" {
		return err
	}
	current["packageFilesState"] = state
	if err := saveDocument(ctx, tx, iacJobFamily, id, current); err != nil {
		return err
	}
	if state == "removed" {
		if _, err = tx.ExecContext(ctx, `DELETE FROM liveops_deployment_doc WHERE family=$1 AND id=$2 AND payload->>'appId'=$3`, iacPackageStagingFamily, key, app); err != nil {
			return err
		}
	}
	return tx.Commit()
}
