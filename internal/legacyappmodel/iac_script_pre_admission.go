package legacyappmodel

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"
)

func publishIACScriptStage(stage *iacPreAdmissionFile, script string) (string, error) {
	identity, err := writeIACScriptStage(stage.work, iacPreAdmissionAnchor, script)
	if err != nil {
		return "", err
	}
	if err := stage.publish(); err != nil {
		return "", modelError("无法发布已核验的 Salt 脚本")
	}
	return identity, nil
}

func (s service) finishIACScriptStages(ctx context.Context, job document, stages []*iacPreAdmissionFile, committed bool) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	for _, stage := range stages {
		accepted := committed
		var err error
		if !accepted {
			accepted, err = s.iacScriptStageAccepted(ctx, job.string("project"), job.string("appid"), job.string("scriptRoot"), stage)
		}
		if err == nil {
			_ = stage.discard(accepted)
		}
		stage.close()
		stage.stages.Close()
	}
}

func (s service) iacScriptStageAccepted(ctx context.Context, environment, app, path string, stage *iacPreAdmissionFile) (bool, error) {
	anchor, err := stage.work.Lstat(iacPreAdmissionAnchor)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	identity := packageFileIdentity(anchor)
	if identity == "" {
		return false, nil
	}
	// The model lock also serializes a finished process's outstanding COMMIT.
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var accepted bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (
 SELECT 1 FROM liveops_deployment_doc ch JOIN liveops_deployment_doc j
 ON j.family=$1 AND j.id=ch.payload->>'parentJobId' AND j.payload->>'project'=$4 AND j.payload->>'appid'=$5
 WHERE ch.family=$2 AND ch.id=$3 AND ch.payload->>'project'=$4 AND ch.payload->>'appid'=$5
 AND ch.payload->>'type'='script' AND ch.payload->>'scriptFile'=$6 AND ch.payload->>'scriptStageSHA256'=$7
 AND ch.payload->>'scriptIdentity'=$8 AND j.payload->>'executor'=$9 AND j.payload->>'scriptRoot'=$10
)`, iacJobFamily, iacSubJobFamily, stage.record.Job, environment, app, stage.record.Target, stage.record.SHA, identity, iacSaltExecutor, path).Scan(&accepted)
	if err != nil {
		return false, err
	}
	return accepted, tx.Commit()
}

func (s service) sweepIACScriptStages(ctx context.Context, environment, app string) error {
	cloud := s.provider.iacScriptCloud(environment, app)
	if cloud == nil || !filepath.IsAbs(cloud.catalog.SaltScriptRoot) {
		return nil
	}
	path := filepath.Clean(cloud.catalog.SaltScriptRoot)
	root, err := os.OpenRoot(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	return sweepIACStageKind(ctx, root, environment, app, iacStageJobScript, func(ctx context.Context, stage *iacPreAdmissionFile) (bool, error) {
		return s.iacScriptStageAccepted(ctx, environment, app, path, stage)
	})
}
