package legacyappmodel

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const (
	iacPreAdmissionDir    = ".liveops-iac-pre-admission-v1"
	iacPreAdmissionIntent = "intent"
	iacPreAdmissionAnchor = "payload"
	iacPreAdmissionDraft  = "intent.new"
)

type iacPreAdmissionIntentRecord struct {
	Job, Target, SHA string
}

type iacStageKind string

const (
	iacStagePackageFile   iacStageKind = ""
	iacStagePackageScript iacStageKind = ".script"
	iacStageJobScript     iacStageKind = ".sub-script"
)

type iacPreAdmissionFile struct {
	salt, stages, work *os.Root
	lock               *os.File
	directory          string
	record             iacPreAdmissionIntentRecord
}

func iacStagePrefix(environment, app string) string {
	return resourceNetworkID("iac-pre-admission", environment, app) + "-"
}

func privateIACStage(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && info.IsDir() && info.Mode().Perm() == 0700 && stat.Uid == uint32(os.Geteuid())
}

func openIACStageDirectory(root *os.Root, name string) (*os.Root, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !privateIACStage(info) {
		return nil, errors.New("IaC 暂存目录不是当前用户的私有目录")
	}
	opened, err := root.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	current, err := opened.Stat(".")
	if err != nil || !os.SameFile(info, current) {
		opened.Close()
		return nil, errors.New("IaC 暂存目录身份已变更")
	}
	return opened, nil
}

func iacStageLock(root *os.Root, nonblocking bool) (*os.File, error) {
	lock, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	flags := syscall.LOCK_EX
	if nonblocking {
		flags |= syscall.LOCK_NB
	}
	for {
		err = syscall.Flock(int(lock.Fd()), flags)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		lock.Close()
		return nil, err
	}
	return lock, nil
}

func lockIACStage(salt, stages *os.Root, name string, nonblocking bool) (*iacPreAdmissionFile, error) {
	work, err := openIACStageDirectory(stages, name)
	if err != nil {
		return nil, err
	}
	lock, err := iacStageLock(work, nonblocking)
	if err != nil {
		work.Close()
		return nil, err
	}
	stage := &iacPreAdmissionFile{salt: salt, stages: stages, work: work, lock: lock, directory: name}
	opened, err := lock.Stat()
	if err == nil {
		var current os.FileInfo
		current, err = stages.Lstat(name)
		if err == nil && !os.SameFile(opened, current) {
			err = os.ErrNotExist
		}
	}
	if err != nil {
		stage.close()
		return nil, err
	}
	return stage, nil
}

func validIACStageTarget(record iacPreAdmissionIntentRecord, kind iacStageKind) bool {
	if !validCloudComputeID(record.Job) || !validCloudComputeID(record.Target) || len(record.SHA) != 64 {
		return false
	}
	if _, err := hex.DecodeString(record.SHA); err != nil {
		return false
	}
	switch kind {
	case iacStagePackageScript:
		return record.Target == "package-"+record.Job+".sh"
	case iacStageJobScript:
		return record.Target == "liveops-"+record.Job+".sh"
	default:
		return strings.HasPrefix(record.Target, "job-"+record.Job+"-")
	}
}

func beginIACStage(root *os.Root, environment, app string, record iacPreAdmissionIntentRecord, script bool) (*iacPreAdmissionFile, error) {
	kind := iacStagePackageFile
	if script {
		kind = iacStagePackageScript
	}
	return beginIACStageKind(root, environment, app, record, kind)
}

func beginIACStageKind(root *os.Root, environment, app string, record iacPreAdmissionIntentRecord, kind iacStageKind) (*iacPreAdmissionFile, error) {
	if !validIACStageTarget(record, kind) {
		return nil, errors.New("IaC 暂存记录无效")
	}
	if err := root.Mkdir(iacPreAdmissionDir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	stages, err := openIACStageDirectory(root, iacPreAdmissionDir)
	if err != nil {
		return nil, err
	}
	// Serialize only directory initialization and intent publication. A sweep
	// seeing an empty directory cannot reclaim it until initialization exits.
	setup, err := iacStageLock(stages, false)
	if err != nil {
		stages.Close()
		return nil, err
	}
	defer setup.Close()
	name := iacStagePrefix(environment, app) + record.Job + string(kind)
	if err := stages.Mkdir(name, 0700); err != nil {
		stages.Close()
		return nil, err
	}
	stage, err := lockIACStage(root, stages, name, false)
	if err != nil {
		stages.Close()
		return nil, err
	}
	stage.record = record
	intent, err := stage.work.OpenFile(iacPreAdmissionDraft, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err == nil {
		writeErr := json.NewEncoder(intent).Encode(record)
		err = errors.Join(writeErr, intent.Close())
	}
	if err == nil {
		err = stage.work.Rename(iacPreAdmissionDraft, iacPreAdmissionIntent)
	}
	if err != nil {
		stage.work.Remove(iacPreAdmissionDraft)
		stage.removeDirectory()
		stage.close()
		stages.Close()
		return nil, err
	}
	return stage, nil
}

func (stage *iacPreAdmissionFile) publish() error {
	// The private name remains a hard-link anchor for the lifespan of the
	// uncommitted request. Link cannot replace a pre-existing target.
	return stage.salt.Link(filepath.Join(iacPreAdmissionDir, stage.directory, iacPreAdmissionAnchor), stage.record.Target)
}

func (stage *iacPreAdmissionFile) close() {
	stage.lock.Close()
	stage.work.Close()
}

func (stage *iacPreAdmissionFile) removeDirectory() error {
	opened, err := stage.lock.Stat()
	if err != nil {
		return err
	}
	current, err := stage.stages.Lstat(stage.directory)
	if errors.Is(err, os.ErrNotExist) || err == nil && !os.SameFile(opened, current) {
		return nil
	}
	if err != nil {
		return err
	}
	err = stage.stages.Remove(stage.directory)
	if errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (stage *iacPreAdmissionFile) discard(committed bool) error {
	if !committed {
		anchor, anchorErr := stage.work.Lstat(iacPreAdmissionAnchor)
		target, targetErr := stage.salt.Lstat(stage.record.Target)
		for _, err := range []error{anchorErr, targetErr} {
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		if anchorErr == nil && targetErr == nil && anchor.Mode().IsRegular() && target.Mode().IsRegular() && os.SameFile(anchor, target) {
			same, err := packageFileMatches(stage.work, iacPreAdmissionAnchor, stage.record.SHA)
			if err != nil {
				return err
			}
			if same {
				current, err := stage.salt.Lstat(stage.record.Target)
				if err != nil && !errors.Is(err, os.ErrNotExist) {
					return err
				}
				if err == nil && os.SameFile(anchor, current) {
					if err := stage.salt.Remove(stage.record.Target); err != nil && !errors.Is(err, os.ErrNotExist) {
						return err
					}
				}
			}
		}
	}
	dir, err := stage.work.Open(".")
	if err != nil {
		return err
	}
	items, readErr := dir.ReadDir(-1)
	dir.Close()
	if readErr != nil {
		return readErr
	}
	for _, item := range items {
		name := item.Name()
		if name == iacPreAdmissionAnchor || strings.HasPrefix(name, ".iac-download-") && validCloudComputeID(name) {
			if err := stage.work.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	if err := stage.work.Remove(iacPreAdmissionIntent); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return stage.removeDirectory()
}

// Take the same model lock as admission. After a killed API loses its flock,
// this waits for an in-flight database commit or rollback to settle.
func (s service) iacPackageAccepted(ctx context.Context, job string) (bool, error) {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var exists bool
	err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc WHERE family=$1 AND id=$2)", iacJobFamily, job).Scan(&exists)
	if err != nil {
		return false, err
	}
	return exists, tx.Commit()
}

func sweepIACStageRoot(ctx context.Context, root *os.Root, environment, app string, script bool, accepted func(context.Context, string) (bool, error)) error {
	kind := iacStagePackageFile
	if script {
		kind = iacStagePackageScript
	}
	return sweepIACStageKind(ctx, root, environment, app, kind, func(ctx context.Context, stage *iacPreAdmissionFile) (bool, error) {
		return accepted(ctx, stage.record.Job)
	})
}

func sweepIACStageKind(ctx context.Context, root *os.Root, environment, app string, kind iacStageKind, accepted func(context.Context, *iacPreAdmissionFile) (bool, error)) error {
	stages, err := openIACStageDirectory(root, iacPreAdmissionDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer stages.Close()
	dir, err := stages.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	prefix := iacStagePrefix(environment, app)
	var failures []error
	for {
		items, readErr := dir.ReadDir(128)
		for _, item := range items {
			if err := ctx.Err(); err != nil {
				return err
			}
			id, matches := strings.CutPrefix(item.Name(), prefix)
			if !matches || !item.IsDir() {
				continue
			}
			itemKind := iacStagePackageFile
			for _, suffix := range []iacStageKind{iacStagePackageScript, iacStageJobScript} {
				if strings.HasSuffix(id, string(suffix)) {
					itemKind = suffix
					break
				}
			}
			id = strings.TrimSuffix(id, string(itemKind))
			if kind != itemKind || !validCloudComputeID(id) {
				continue
			}
			if err := reclaimIACStage(ctx, root, stages, item.Name(), id, kind, accepted); err != nil {
				failures = append(failures, err)
			}
		}
		if readErr == io.EOF {
			return errors.Join(failures...)
		}
		if readErr != nil {
			return errors.Join(errors.Join(failures...), readErr)
		}
	}
}

func reclaimIACStage(ctx context.Context, root, stages *os.Root, name, id string, kind iacStageKind, accepted func(context.Context, *iacPreAdmissionFile) (bool, error)) error {
	stage, err := lockIACStage(root, stages, name, true)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.EWOULDBLOCK) {
		return nil
	}
	if err != nil {
		return err
	}
	defer stage.close()
	info, err := stage.work.Lstat(iacPreAdmissionIntent)
	if errors.Is(err, os.ErrNotExist) {
		setup, err := iacStageLock(stages, true)
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil
		}
		if err != nil {
			return err
		}
		defer setup.Close()
		draft, err := stage.work.Lstat(iacPreAdmissionDraft)
		if err == nil && draft.Mode().IsRegular() && draft.Mode().Perm() == 0600 {
			err = stage.work.Remove(iacPreAdmissionDraft)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return stage.removeDirectory()
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > 2048 {
		return nil
	}
	intent, err := stage.work.ReadFile(iacPreAdmissionIntent)
	if err != nil {
		return err
	}
	if json.Unmarshal(intent, &stage.record) != nil || stage.record.Job != id || !validIACStageTarget(stage.record, kind) {
		return nil
	}
	committed, err := accepted(ctx, stage)
	if err != nil {
		return err
	}
	return stage.discard(committed)
}

func (s service) sweepIACPackagePreAdmission(ctx context.Context, environment, app string) error {
	return errors.Join(s.sweepIACPackageStages(ctx, environment, app), s.sweepIACScriptStages(ctx, environment, app))
}

func (s service) sweepIACPackageStages(ctx context.Context, environment, app string) error {
	cloud := s.provider.iacPackageCloud(environment, app)
	if cloud == nil {
		return nil
	}
	var failures []error
	for _, item := range []struct {
		directory string
		script    bool
	}{
		{cloud.catalog.SaltFileRoot, false}, {cloud.catalog.SaltScriptRoot, true},
	} {
		if !filepath.IsAbs(item.directory) {
			continue
		}
		root, err := os.OpenRoot(item.directory)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err == nil {
			err = sweepIACStageRoot(ctx, root, environment, app, item.script, s.iacPackageAccepted)
			root.Close()
		}
		if err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}
