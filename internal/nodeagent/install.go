package nodeagent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"
)

const maxArtifact = 128 << 20
const maxConfig = 1 << 20

var applicationPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

type manifest struct {
	PackageFormat string `json:"packageFormat,omitempty"`
	TaskID        string `json:"taskId"`
	ReleaseID     string `json:"releaseId"`
	ArtifactID    string `json:"artifactId"`
	ArtifactSHA   string `json:"artifactSha256"`
	ConfigSHA     string `json:"configSha256"`
	Size          int64  `json:"size"`
}

func workManifest(w *work) manifest {
	return manifest{PackageFormat: w.PackageFormat, TaskID: w.TaskID, ReleaseID: w.ReleaseID, ArtifactID: w.ArtifactID, ArtifactSHA: w.SHA256, ConfigSHA: w.ConfigSHA256, Size: w.Size}
}

func safeComponent(value string, limit int) bool {
	return len(value) > 0 && len(value) <= limit && utf8.ValidString(value) && value != "." && value != ".." && !strings.ContainsAny(value, `/\`) && strings.IndexFunc(value, unicode.IsControl) < 0
}

func lowercaseDigest(value string) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == sha256.Size && strings.ToLower(value) == value
}

func validateWork(w *work) error {
	if !applicationPattern.MatchString(w.Application) || !safeComponent(w.Environment, 80) || !safeComponent(w.TaskID, 128) ||
		!safeComponent(w.InstallKey, 128) || w.InstallKey != w.TaskID || strings.HasPrefix(w.InstallKey, ".") ||
		!safeComponent(w.ReleaseID, 128) || w.Attempt < 1 || w.LeaseSeconds < 1 || !lowercaseDigest(w.LeaseToken) || !lowercaseDigest(w.SHA256) ||
		!lowercaseDigest(w.ConfigSHA256) || w.Size < 1 || w.Size > maxArtifact || len(w.Config) > maxConfig {
		return errors.New("无效任务")
	}
	config := sha256.Sum256([]byte(w.Config))
	if hex.EncodeToString(config[:]) != w.ConfigSHA256 {
		return errors.New("配置摘要不一致")
	}
	return nil
}

func ensureRoot(raw string) (string, error) {
	root, err := filepath.Abs(raw)
	if err != nil {
		return "", err
	}
	if root == string(filepath.Separator) {
		return "", errors.New("安装目录必须是专用目录")
	}
	if err = os.MkdirAll(root, 0700); err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	if resolved != root {
		return "", errors.New("安装目录不能通过符号链接访问")
	}
	info, err := os.Stat(root)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode().Perm()&0022 != 0 {
		return "", errors.New("安装目录不能由其他用户写入")
	}
	return root, nil
}

func lockRoot(root string) (*os.File, error) {
	return lockNodeDirectory(root, ".liveops-agent.lock")
}

func lockNodeDirectory(root, name string) (*os.File, error) {
	path := filepath.Join(root, name)
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_CREAT|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0600)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		return nil, errors.New("安装目录已由另一个节点代理使用")
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		file.Close()
		return nil, errors.New("节点代理锁文件无效")
	}
	return file, nil
}

func managedDirectory(parent, component string) (string, error) {
	path := filepath.Join(parent, component)
	mkdirErr := os.Mkdir(path, 0700)
	if mkdirErr != nil && !errors.Is(mkdirErr, os.ErrExist) {
		return "", mkdirErr
	}
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode().Perm()&0022 != 0 {
		return "", errors.New("安装目录层级不受代理控制")
	}
	if mkdirErr == nil {
		if err := syncDirectory(parent); err != nil {
			return "", err
		}
	}
	return path, nil
}

func (a *agent) locations(w *work) (string, string, error) {
	app, err := managedDirectory(a.opts.Root, w.Application)
	if err != nil {
		return "", "", err
	}
	env, err := managedDirectory(app, w.Environment)
	if err != nil {
		return "", "", err
	}
	versions, err := managedDirectory(env, "versions")
	return env, versions, err
}

func (a *agent) stage(ctx context.Context, w *work) (string, error) {
	policy, err := a.softwarePolicyFor(w)
	if err != nil {
		return "", err
	}
	_, versions, err := a.locations(w)
	if err != nil {
		return "", err
	}
	stage, err := os.MkdirTemp(versions, ".pending-")
	if err != nil {
		return "", err
	}
	success := false
	defer func() {
		if !success {
			os.RemoveAll(stage)
		}
	}()
	res, err := a.request(ctx, http.MethodGet, "/liveops/api/v1/agent/tasks/"+url.PathEscape(w.TaskID)+"/artifact", w.LeaseToken, nil)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.ContentLength >= 0 && res.ContentLength != w.Size {
		return "", errors.New("大小不一致")
	}
	if err = savePayload(filepath.Join(stage, "payload"), res.Body, w.Size, w.SHA256); err != nil {
		return "", err
	}
	if policy != nil && policy.Format == softwareElasticTar {
		if err = a.prepareSoftwareCache(ctx, w, policy.CacheDir, filepath.Join(stage, "payload")); err != nil {
			return "", err
		}
	}
	if err = stageSoftwarePackage(ctx, stage, policy); err != nil {
		return "", err
	}
	if err = writeFileSynced(filepath.Join(stage, "config"), []byte(w.Config)); err != nil {
		return "", err
	}
	if policy != nil && policy.Format == softwareElasticTar {
		if err = stageElasticConfiguration(ctx, stage, w.Config); err != nil {
			return "", err
		}
	}
	raw, err := json.Marshal(workManifest(w))
	if err != nil {
		return "", err
	}
	if err = writeFileSynced(filepath.Join(stage, "manifest.json"), raw); err != nil {
		return "", err
	}
	if err = syncDirectory(stage); err != nil {
		return "", err
	}
	success = true
	return stage, nil
}

func savePayload(path string, reader io.Reader, size int64, expect string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	sum := sha256.New()
	copied, err := io.Copy(io.MultiWriter(f, sum), io.LimitReader(reader, size+1))
	if err != nil {
		return err
	}
	if copied < size {
		return io.ErrUnexpectedEOF
	}
	if copied != size || hex.EncodeToString(sum.Sum(nil)) != expect {
		return errors.New("制品摘要不一致")
	}
	if err = f.Sync(); err != nil {
		return err
	}
	return f.Close()
}

func writeFileSynced(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err = f.Write(data); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	return f.Close()
}

func syncDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func verifyVersion(dir string, w *work) error {
	return verifyKnownVersion(dir, workManifest(w))
}

func verifyKnownVersion(dir string, expected manifest) error {
	data, err := versionManifest(dir)
	if err != nil {
		return err
	}
	if data != expected {
		return errors.New("版本清单不一致")
	}
	if err := verifyVersionFiles(dir, data); err != nil {
		return err
	}
	return verifySoftwarePackage(dir, expectedSoftwarePackage(data.PackageFormat))
}

func versionManifest(dir string) (manifest, error) {
	var data manifest
	info, err := os.Lstat(dir)
	if err != nil {
		return data, err
	}
	if !info.IsDir() || info.Mode().Perm()&0022 != 0 {
		return data, errors.New("版本目录无效")
	}
	raw, err := readManagedFile(filepath.Join(dir, "manifest.json"), 4096)
	if err != nil {
		return data, err
	}
	err = json.Unmarshal(raw, &data)
	if err != nil || !validInstallManifest(data) || data.TaskID != filepath.Base(dir) {
		return data, errors.New("版本清单无效")
	}
	return data, nil
}

func validInstallManifest(data manifest) bool {
	return safeInstallKey(data.TaskID) && safeComponent(data.ReleaseID, 128) && lowercaseDigest(data.ArtifactSHA) &&
		lowercaseDigest(data.ConfigSHA) && data.Size > 0 && data.Size <= maxArtifact &&
		(data.PackageFormat == "" || len(softwareExecutablePaths(data.PackageFormat)) != 0)
}

func verifyVersionFiles(dir string, data manifest) error {
	if err := verifyFileDigest(filepath.Join(dir, "payload"), data.Size, data.ArtifactSHA); err != nil {
		return err
	}
	config, err := readManagedFile(filepath.Join(dir, "config"), maxConfig)
	if err != nil {
		return err
	}
	hash := sha256.Sum256(config)
	if hex.EncodeToString(hash[:]) != data.ConfigSHA {
		return errors.New("已安装配置摘要不一致")
	}
	if data.PackageFormat == softwareElasticTar {
		return verifyElasticConfiguration(dir, int64(len(config)), data.ConfigSHA)
	}
	return nil
}

func openManagedFile(path string, maximum int64) (*os.File, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maximum {
		file.Close()
		return nil, errors.New("本地文件无效")
	}
	return file, nil
}

func readManagedFile(path string, max int64) ([]byte, error) {
	f, err := openManagedFile(path, max)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, max+1))
}

func verifyFileDigest(path string, size int64, hash string) error {
	f, err := openManagedFile(path, size)
	if err != nil {
		return err
	}
	defer f.Close()
	sum := sha256.New()
	n, err := io.Copy(sum, io.LimitReader(f, size+1))
	if err != nil {
		return err
	}
	if n != size || hex.EncodeToString(sum.Sum(nil)) != hash {
		return errors.New("已安装文件摘要不一致")
	}
	return nil
}

func (a *agent) verifyCurrent(w *work) (bool, error) {
	policy, err := a.softwarePolicyFor(w)
	if err != nil {
		return false, err
	}
	env, versions, err := a.locations(w)
	if err != nil {
		return false, err
	}
	key, err := currentInstallKey(env)
	if err != nil {
		return false, err
	}
	if key != w.InstallKey {
		return false, nil
	}
	final := filepath.Join(versions, w.InstallKey)
	if err := verifyVersion(final, w); err != nil {
		return true, err
	}
	return true, verifySoftwarePackage(final, policy)
}

func safeInstallKey(key string) bool {
	return safeComponent(key, 128) && !strings.HasPrefix(key, ".")
}

func currentInstallKey(env string) (string, error) {
	target, err := os.Readlink(filepath.Join(env, "current"))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	key, ok := strings.CutPrefix(target, "versions/")
	if !ok || !safeInstallKey(key) {
		return "", errors.New("当前版本指针超出受控版本目录")
	}
	return key, nil
}

func (a *agent) install(ctx context.Context, w *work, staged string) error {
	policy, err := a.softwarePolicyFor(w)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	env, versions, err := a.locations(w)
	if err != nil {
		return err
	}
	final := filepath.Join(versions, w.InstallKey)
	if _, err := os.Lstat(final); errors.Is(err, os.ErrNotExist) {
		if err := os.Rename(staged, final); err != nil {
			return err
		}
		if err := syncDirectory(versions); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if err := verifyVersion(final, w); err != nil {
		return err
	}
	if err := verifySoftwarePackage(final, policy); err != nil {
		return err
	}
	if policy != nil {
		for _, directory := range []string{a.opts.Root, filepath.Dir(env), env, versions} {
			if err := enableSoftwareTraversal(directory); err != nil {
				return err
			}
		}
	}
	return switchCurrent(ctx, env, w.InstallKey)
}

func switchCurrent(ctx context.Context, env, key string) error {
	if _, err := currentInstallKey(env); err != nil {
		return err
	}
	link := filepath.Join(env, "current")
	if key == "" {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := os.Remove(link); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return syncDirectory(env)
	}
	if !safeInstallKey(key) {
		return errors.New("目标版本超出受控版本目录")
	}
	swap, err := os.MkdirTemp(env, ".activate-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(swap)
	temporary := filepath.Join(swap, "next")
	if err := os.Symlink(filepath.Join("versions", key), temporary); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Rename(temporary, link); err != nil {
		return err
	}
	return syncDirectory(env)
}
