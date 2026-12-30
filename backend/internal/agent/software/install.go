package software

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

type Manifest struct {
	PackageFormat string `json:"packageFormat,omitempty"`
	TaskID        string `json:"taskId"`
	ReleaseID     string `json:"releaseId"`
	ArtifactID    string `json:"artifactId"`
	ArtifactSHA   string `json:"artifactSha256"`
	ConfigSHA     string `json:"configSha256"`
	Size          int64  `json:"size"`
}

func workManifest(w *agentproto.ReleaseWork) Manifest {
	return Manifest{PackageFormat: w.PackageFormat, TaskID: w.TaskID, ReleaseID: w.ReleaseID, ArtifactID: w.ArtifactID, ArtifactSHA: w.SHA256, ConfigSHA: w.ConfigSHA256, Size: w.Size}
}

func ValidateWork(w *agentproto.ReleaseWork) error {
	if !transport.ApplicationPattern.MatchString(w.Application) || !transport.SafeComponent(w.TaskID, 128) ||
		!transport.SafeComponent(w.InstallKey, 128) || w.InstallKey != w.TaskID || strings.HasPrefix(w.InstallKey, ".") ||
		!transport.SafeComponent(w.ReleaseID, 128) || w.Attempt < 1 || w.LeaseSeconds < 1 || !transport.LowercaseDigest(w.LeaseToken) || !transport.LowercaseDigest(w.SHA256) ||
		!transport.LowercaseDigest(w.ConfigSHA256) || w.Size < 1 || w.Size > transport.MaxArtifact || len(w.Config) > transport.MaxConfig {
		return errors.New("无效任务")
	}
	// 仅核对时按本地安装清单中的原摘要匹配，服务端不再下发配置内容。
	if w.Reconcile && w.Config == "" {
		return nil
	}
	config := sha256.Sum256([]byte(w.Config))
	if hex.EncodeToString(config[:]) != w.ConfigSHA256 {
		return errors.New("配置摘要不一致")
	}
	return nil
}

func (a *Manager) Locations(w *agentproto.ReleaseWork) (string, string, error) {
	app, err := transport.ManagedDirectory(a.Opts.Root, w.Application)
	if err != nil {
		return "", "", err
	}
	versions, err := transport.ManagedDirectory(app, "versions")
	return app, versions, err
}

func (a *Manager) Stage(ctx context.Context, w *agentproto.ReleaseWork) (string, error) {
	if w.Reconcile || w.Cancel {
		return "", errors.New("核对或取消任务不能执行安装")
	}
	policy, err := a.SoftwarePolicyFor(w)
	if err != nil {
		return "", err
	}
	_, versions, err := a.Locations(w)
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
	res, err := a.Request(ctx, http.MethodGet, agentproto.TaskPath(w.TaskID)+agentproto.TaskArtifact, w.LeaseToken, nil)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.ContentLength >= 0 && res.ContentLength != w.Size {
		return "", errors.New("大小不一致")
	}
	if err = SavePayload(filepath.Join(stage, "payload"), res.Body, w.Size, w.SHA256); err != nil {
		return "", err
	}
	if policy != nil && policy.Format == SoftwareElasticTar {
		if err = a.prepareSoftwareCache(ctx, w, policy.CacheDir, filepath.Join(stage, "payload")); err != nil {
			return "", err
		}
	}
	if err = StageSoftwarePackage(ctx, stage, policy); err != nil {
		return "", err
	}
	if err = transport.WriteFileSynced(filepath.Join(stage, "config"), []byte(w.Config)); err != nil {
		return "", err
	}
	if policy != nil && policy.Format == SoftwareElasticTar {
		if err = StageElasticConfiguration(ctx, stage, w.Config); err != nil {
			return "", err
		}
	}
	raw, err := json.Marshal(workManifest(w))
	if err != nil {
		return "", err
	}
	if err = transport.WriteFileSynced(filepath.Join(stage, "manifest.json"), raw); err != nil {
		return "", err
	}
	if err = transport.SyncDirectory(stage); err != nil {
		return "", err
	}
	success = true
	return stage, nil
}

func SavePayload(path string, reader io.Reader, size int64, expect string) error {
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

func verifyVersion(dir string, w *agentproto.ReleaseWork) error {
	return verifyKnownVersion(dir, workManifest(w))
}

func verifyKnownVersion(dir string, expected Manifest) error {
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
	return VerifySoftwarePackage(dir, expectedSoftwarePackage(data.PackageFormat))
}

func versionManifest(dir string) (Manifest, error) {
	var data Manifest
	info, err := os.Lstat(dir)
	if err != nil {
		return data, err
	}
	if !info.IsDir() || info.Mode().Perm()&0022 != 0 {
		return data, errors.New("版本目录无效")
	}
	raw, err := transport.ReadManagedFile(filepath.Join(dir, "manifest.json"), 4096)
	if err != nil {
		return data, err
	}
	err = json.Unmarshal(raw, &data)
	if err != nil || !validInstallManifest(data) || data.TaskID != filepath.Base(dir) {
		return data, errors.New("版本清单无效")
	}
	return data, nil
}

func validInstallManifest(data Manifest) bool {
	return safeInstallKey(data.TaskID) && transport.SafeComponent(data.ReleaseID, 128) && transport.LowercaseDigest(data.ArtifactSHA) &&
		transport.LowercaseDigest(data.ConfigSHA) && data.Size > 0 && data.Size <= transport.MaxArtifact &&
		(data.PackageFormat == "" || len(SoftwareExecutablePaths(data.PackageFormat)) != 0)
}

func verifyVersionFiles(dir string, data Manifest) error {
	if err := verifyFileDigest(filepath.Join(dir, "payload"), data.Size, data.ArtifactSHA); err != nil {
		return err
	}
	config, err := transport.ReadManagedFile(filepath.Join(dir, "config"), transport.MaxConfig)
	if err != nil {
		return err
	}
	hash := sha256.Sum256(config)
	if hex.EncodeToString(hash[:]) != data.ConfigSHA {
		return errors.New("已安装配置摘要不一致")
	}
	if data.PackageFormat == SoftwareElasticTar {
		return verifyElasticConfiguration(dir, int64(len(config)), data.ConfigSHA)
	}
	return nil
}

func verifyFileDigest(path string, size int64, hash string) error {
	f, err := transport.OpenManagedFile(path, size)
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

func (a *Manager) VerifyCurrent(w *agentproto.ReleaseWork) (bool, error) {
	policy, err := a.SoftwarePolicyFor(w)
	if err != nil {
		return false, err
	}
	app, versions, err := a.Locations(w)
	if err != nil {
		return false, err
	}
	key, err := CurrentInstallKey(app)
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
	return true, VerifySoftwarePackage(final, policy)
}

func safeInstallKey(key string) bool {
	return transport.SafeComponent(key, 128) && !strings.HasPrefix(key, ".")
}

func CurrentInstallKey(app string) (string, error) {
	target, err := os.Readlink(filepath.Join(app, "current"))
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

func (a *Manager) Install(ctx context.Context, w *agentproto.ReleaseWork, staged string) error {
	policy, err := a.SoftwarePolicyFor(w)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	app, versions, err := a.Locations(w)
	if err != nil {
		return err
	}
	final := filepath.Join(versions, w.InstallKey)
	if _, err := os.Lstat(final); errors.Is(err, os.ErrNotExist) {
		if err := os.Rename(staged, final); err != nil {
			return err
		}
		if err := transport.SyncDirectory(versions); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if err := verifyVersion(final, w); err != nil {
		return err
	}
	if err := VerifySoftwarePackage(final, policy); err != nil {
		return err
	}
	if policy != nil {
		for _, directory := range []string{a.Opts.Root, app, versions} {
			if err := enableSoftwareTraversal(directory); err != nil {
				return err
			}
		}
	}
	return SwitchCurrent(ctx, app, w.InstallKey)
}

func SwitchCurrent(ctx context.Context, app, key string) error {
	if _, err := CurrentInstallKey(app); err != nil {
		return err
	}
	link := filepath.Join(app, "current")
	if key == "" {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := os.Remove(link); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return transport.SyncDirectory(app)
	}
	if !safeInstallKey(key) {
		return errors.New("目标版本超出受控版本目录")
	}
	swap, err := os.MkdirTemp(app, ".activate-")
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
	return transport.SyncDirectory(app)
}
