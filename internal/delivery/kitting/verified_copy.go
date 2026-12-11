package kitting

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hash/fnv"
	"io"
	"os"
	"path"
	"path/filepath"
	"sync/atomic"
	"time"

	"hiops/internal/delivery/wire"
	"hiops/internal/objectstore"
	"hiops/internal/software"
)

// DefaultMaxVerifiedArtifactBytes is the default streaming transfer limit (10 GiB),
// configurable at runtime via SetMaxArtifactTransferBytes (问题 28d / P5-16).
const DefaultMaxVerifiedArtifactBytes int64 = 10 << 30

var configuredMaxVerifiedArtifactBytes atomic.Int64

func init() {
	configuredMaxVerifiedArtifactBytes.Store(DefaultMaxVerifiedArtifactBytes)
}

// MaxArtifactTransferBytes returns the active per-artifact streaming transfer size limit.
func MaxArtifactTransferBytes() int64 {
	if n := configuredMaxVerifiedArtifactBytes.Load(); n > 0 {
		return n
	}
	return DefaultMaxVerifiedArtifactBytes
}

// SetMaxArtifactTransferBytes updates the active per-artifact streaming transfer size cap.
func SetMaxArtifactTransferBytes(limit int64) {
	if limit <= 0 {
		configuredMaxVerifiedArtifactBytes.Store(DefaultMaxVerifiedArtifactBytes)
		return
	}
	configuredMaxVerifiedArtifactBytes.Store(limit)
}

type artifactSource func() (io.ReadCloser, error)

func artifactHash(ctx context.Context, r io.Reader, size int64) ([32]byte, error) {
	var digest [32]byte
	maxBytes := MaxArtifactTransferBytes()
	if size < 0 || size > maxBytes {
		return digest, errors.New("制品大小无效")
	}
	hash := sha256.New()
	buf := make([]byte, 256<<10)
	count, err := io.CopyBuffer(hash, &io.LimitedReader{R: r, N: size + 1}, buf)
	if err != nil || count != size || ctx.Err() != nil {
		return digest, errors.New("制品字节数或读取结果未确认")
	}
	copy(digest[:], hash.Sum(nil))
	return digest, nil
}

var errArtifactReceiptUnconfirmed = errors.New("目标仓库写入结果仍未确认")

func (j packageJob) executeVerifiedCopy(ctx context.Context) (bool, string) {
	if err := j.copyVerifiedArtifact(ctx, nil); err != nil {
		return false, err.Error()
	}
	return true, "目标仓库字节和 SHA-256 已复核"
}

func (j packageJob) copyVerifiedArtifact(ctx context.Context, beforePublish func(int64, [sha256.Size]byte, artifactTargetVersion) error) error {
	body, size, err := j.openMoveSource(ctx)
	if err != nil {
		return errors.New("源仓库读取失败")
	}
	defer body.Close()
	maxBytes := MaxArtifactTransferBytes()
	if size > maxBytes {
		return errors.New("源制品超出可核对大小")
	}
	directory, release, err := software.NewDownloadStage()
	if err != nil {
		return errors.New("无法暂存源制品")
	}
	defer release()
	staged := filepath.Join(directory, "artifact")
	file, err := os.OpenFile(staged, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return errors.New("无法暂存源制品")
	}
	hash := sha256.New()
	buf := make([]byte, 256<<10)
	n, err := io.CopyBuffer(io.MultiWriter(file, hash), io.LimitReader(body, maxBytes+1), buf)
	closeErr := file.Close()
	_ = body.Close()
	if err != nil || closeErr != nil || n > maxBytes || size >= 0 && size != n || ctx.Err() != nil {
		return errors.New("源制品字节未完整取得")
	}
	var digest [32]byte
	copy(digest[:], hash.Sum(nil))
	return j.publishArtifact(ctx, j.dst, n, digest, func() (io.ReadCloser, error) { return os.Open(staged) }, beforePublish)
}

type artifactTargetVersion struct {
	objectstore.ObjectVersion
	size int64
	file os.FileInfo
}

func (v artifactTargetVersion) matches(size int64, digest [sha256.Size]byte) bool {
	return v.Exists && v.size == size && v.SHA256 == digest
}

func (v artifactTargetVersion) sameVersion(other artifactTargetVersion) bool {
	if v.ObjectVersion != other.ObjectVersion || v.size != other.size {
		return false
	}
	if v.file != nil && other.file != nil {
		return os.SameFile(v.file, other.file) && v.file.ModTime().Equal(other.file.ModTime())
	}
	return v.file == nil && other.file == nil
}

func (j packageJob) readArtifactTarget(ctx context.Context, key string) (artifactTargetVersion, error) {
	var version artifactTargetVersion
	var body io.ReadCloser
	var err error
	if j.stores.targetDir != "" {
		source := packageJob{sourceDir: j.stores.targetDir, src: key}
		body, version.size, err = source.openMoveSource(ctx)
	} else {
		body, version.size, version.ETag, err = j.stores.target.OpenObjectWithETag(ctx, j.stores.to, key)
	}
	if errors.Is(err, objectstore.ErrObjectNotFound) || errors.Is(err, os.ErrNotExist) {
		return artifactTargetVersion{}, nil
	}
	if err != nil {
		return version, errors.New("目标仓库未能核对制品")
	}
	defer body.Close()
	version.Exists = true
	if file, ok := body.(*os.File); ok {
		version.file, err = file.Stat()
		if err != nil {
			return version, errors.New("目标文件版本未确认")
		}
	}
	maxBytes := MaxArtifactTransferBytes()
	if version.size > maxBytes && (version.file != nil || version.ETag != "") {
		// An authoritative version is enough to replace a larger prior
		// object. It cannot equal the bounded source snapshot.
		return version, nil
	}
	if version.size >= 0 {
		version.SHA256, err = artifactHash(ctx, body, version.size)
	} else {
		hash := sha256.New()
		buf := make([]byte, 256<<10)
		version.size, err = io.CopyBuffer(hash, io.LimitReader(body, maxBytes+1), buf)
		if err == nil && (version.size > maxBytes || ctx.Err() != nil) {
			err = errors.New("目标制品大小无效")
		}
		copy(version.SHA256[:], hash.Sum(nil))
	}
	if err != nil {
		return version, errors.New("目标制品字节读取未完整确认")
	}
	return version, nil
}

var artifactPublicationLocks = func() [64]chan struct{} {
	var locks [64]chan struct{}
	for i := range locks {
		locks[i] = make(chan struct{}, 1)
	}
	return locks
}()

func (j packageJob) publishVerifiedArtifact(ctx context.Context, key string, size int64, digest [32]byte, open artifactSource) error {
	return j.publishArtifact(ctx, key, size, digest, open, nil)
}

func (j packageJob) publishArtifact(ctx context.Context, key string, size int64, digest [32]byte, open artifactSource, beforePublish func(int64, [sha256.Size]byte, artifactTargetVersion) error) error {
	if !wire.ValidTemplatePath(key) {
		return errors.New("目标制品路径无效")
	}
	// Serialize local workers for the same target, including mounted kit directories and older
	// object-store implementations that provide only plain PUT.
	if !j.stores.target.IsNative() {
		hasher := fnv.New32a()
		_, _ = io.WriteString(hasher, j.stores.targetDir+"\x00"+j.stores.target.Endpoint+"\x00"+j.stores.to+"\x00"+key)
		mutex := artifactPublicationLocks[hasher.Sum32()%uint32(len(artifactPublicationLocks))]
		select {
		case mutex <- struct{}{}:
			defer func() { <-mutex }()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	prior, err := j.readArtifactTarget(ctx, key)
	if err != nil {
		return err
	}
	if beforePublish != nil {
		if err := beforePublish(size, digest, prior); err != nil {
			return err
		}
	}
	if prior.matches(size, digest) {
		return nil
	}
	body, err := open()
	if err != nil {
		return errors.New("已校验的制品无法重新读取")
	}
	defer body.Close()
	recheck := func(check context.Context) error {
		actual, err := j.readArtifactTarget(check, key)
		if err != nil {
			return err
		}
		if !actual.sameVersion(prior) {
			return objectstore.ErrObjectVersionChanged
		}
		return nil
	}
	// Leave time in the parent context to read the target after a lost reply.
	upload, cancel := context.WithTimeout(ctx, 150*time.Second)
	switch {
	case j.stores.targetDir != "":
		err = saveArtifactOnKitMount(upload, j.stores.targetDir, key, size, body, prior, recheck)
	case prior.Exists && prior.ETag == "" && !j.stores.target.IsNative():
		if err = recheck(upload); err == nil {
			err = j.stores.target.PutStreamAtVersion(upload, j.stores.to, key, body, size, prior.ObjectVersion)
		}
	default:
		err = j.stores.target.PutStreamAtVersion(upload, j.stores.to, key, body, size, prior.ObjectVersion)
		if errors.Is(err, objectstore.ErrObjectConditionUnsupported) {
			// Some legacy object-store servers do not recognize conditional PUT.
			// Recheck actual bytes before using the original plain PUT format.
			if err = recheck(upload); err == nil {
				var retry io.ReadCloser
				retry, err = open()
				if err == nil {
					err = j.stores.target.PutStream(upload, j.stores.to, key, retry, size)
					_ = retry.Close()
				}
			}
		}
	}
	cancel()
	actual, verifyErr := j.readArtifactTarget(ctx, key)
	if verifyErr != nil {
		if j.middle != nil || j.sameStore != nil {
			return errArtifactReceiptUnconfirmed
		}
		return verifyErr
	}
	if actual.matches(size, digest) {
		return nil
	}
	if errors.Is(err, objectstore.ErrObjectVersionChanged) || !actual.sameVersion(prior) {
		return errors.New("目标在本次替换期间变更，复核后与源制品不一致")
	}
	if err != nil {
		return errors.New("目标仓库写入未获得有效回执")
	}
	return errors.New("目标仓库完成后未找到匹配源快照的制品")
}

func saveArtifactOnKitMount(ctx context.Context, directory, key string, size int64, body io.Reader, previous artifactTargetVersion, recheck func(context.Context) error) error {
	if !filepath.IsAbs(directory) {
		return errors.New("目标文件目录必须为绝对路径")
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return err
	}
	defer root.Close()
	parent := path.Dir(key)
	if err := root.MkdirAll(parent, 0700); err != nil {
		return err
	}
	var suffix [16]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return err
	}
	name := path.Join(parent, ".hiops-transfer-"+hex.EncodeToString(suffix[:]))
	file, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(name)
	n, err := io.Copy(file, io.LimitReader(body, size+1))
	if err == nil && n != size {
		err = io.ErrUnexpectedEOF
	}
	if err == nil && previous.file != nil {
		err = file.Chmod(previous.file.Mode().Perm())
	}
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := recheck(ctx); err != nil {
		return err
	}
	if previous.Exists {
		return root.Rename(name, key)
	}
	return root.Link(name, key)
}
