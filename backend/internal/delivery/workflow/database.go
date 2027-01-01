package workflow

import (
	"context"
	"database/sql"
	"errors"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/environment/dbconn"
	"hiops/internal/execution"
	"hiops/internal/httpx"
)

// DatabaseStep holds the frozen references in a product SQL execution.
// Product and SQL text come from the admitted project and version store.
type DatabaseStep struct {
	TargetKey           string                 `json:"targetKey"`
	RegisteredName      string                 `json:"-"`
	Product             string                 `json:"-"`
	EnvID               string                 `json:"envId"`
	VersionID           string                 `json:"versionId"`
	ServiceName         string                 `json:"serviceName"`
	ParamSnapshotID     string                 `json:"paramSnapshotId"`
	Connection          version.ConnectionSpec `json:"connection"`
	SQLFile             string                 `json:"sqlFile"`
	SQLDigest           string                 `json:"sqlSha256"`
	FileID              string                 `json:"-"`
	SQLVersion          string                 `json:"sqlVersion"`
	IsRollback          bool                   `json:"isRollback"`
	RollbackChain       []SQLRollbackStep      `json:"rollbackChain"`
	RollbackFromVersion string                 `json:"rollbackFromSqlVersion"`
	TimeoutSeconds      int                    `json:"timeoutSeconds"`
}

// LoadDatabaseStep binds both forward and reverse scripts to the exact plan
// before loading any executable text. Never accept inline SQL for a product.
func (s *Service) LoadDatabaseStep(ctx context.Context, req execution.DispatchRequest, in *DatabaseStep) error {
	if in.EnvID == "" || in.EnvID != req.EnvID || in.ParamSnapshotID == "" || in.Connection.Name == "" {
		return errors.New("交付 SQL 需要本环境的版本脚本和产品声明的数据库连接")
	}
	var it PlanItem
	var file, sqlVersion, connection, fileID, digest string
	err := s.DB.QueryRowContext(ctx, `SELECT p.product,i.service_name,i.target_key,i.from_version,i.to_version_id,i.artifact_digest,i.action,
 v.sql_file,v.sql_version,v.connection_name,f.file_id,a.sha256
 FROM delivery_v2_plan_items i JOIN delivery_v2_projects p ON p.id=i.project_id AND p.environment_id=i.environment_id
 JOIN delivery_product_versions pv ON pv.id=i.to_version_id AND pv.product=p.product
 JOIN delivery_version_services v ON v.version_id=pv.id AND v.service_name=i.service_name
 JOIN delivery_version_files f ON f.version_id=v.version_id AND f.service_name=v.service_name AND f.kind='sql' AND f.rel_path=v.sql_file
 JOIN artifact_files a ON a.id=f.file_id AND a.scope='' AND a.published_at IS NOT NULL AND a.text_utf8
 WHERE i.environment_id=$1 AND i.execution_id=$2 AND i.execution_step_id=$3 AND i.target_kind='database'
 AND i.service_name=$4 AND i.param_snapshot_id=$5 AND p.param_snapshot_id=$5 AND p.execution_run_id=i.execution_id`,
		req.EnvID, req.RunID, req.StepID, in.ServiceName, in.ParamSnapshotID).Scan(&in.Product, &it.ServiceName, &it.TargetKey, &it.FromVersion, &it.ToVersionID, &it.ArtifactDigest, &it.Action, &file, &sqlVersion, &connection, &fileID, &digest)
	if err != nil || req.TargetKind != execution.TargetDatabase || it.TargetKey != req.TargetKey || it.TargetKey != in.TargetKey || in.IsRollback != (it.Action == ActionRollback) {
		return errors.New("找不到已绑定的数据库计划项")
	}
	in.RegisteredName, err = site.DatabaseName(in.Product, it.TargetKey)
	if err != nil {
		return err
	}
	if !in.IsRollback {
		if in.VersionID != it.ToVersionID || file != in.SQLFile || connection != in.Connection.Name || sqlVersion != in.SQLVersion {
			return errors.New("SQL 文件、版本或数据库连接与计划不符")
		}
		if in.SQLDigest != digest {
			return errors.New("版本库中的 SQL 文件与计划不符")
		}
		in.FileID = fileID
		return nil
	}
	var proj Project
	proj.EnvID, proj.Product = req.EnvID, in.Product
	live, err := s.readLiveSource(ctx, proj, it)
	if err != nil {
		return err
	}
	chain, err := s.rollbackChain(ctx, live, it.ToVersionID)
	if err != nil {
		return err
	}
	if rollbackDigest(chain) != it.ArtifactDigest || rollbackDigest(in.RollbackChain) != it.ArtifactDigest {
		return staleSource(it, "数据库回退链已变更")
	}
	first := chain[0]
	if first.VersionID != in.VersionID || first.SQLFile != in.SQLFile || first.RollbackFromSQLVersion != in.RollbackFromVersion ||
		chain[len(chain)-1].SQLVersion != in.SQLVersion || first.Connection != in.Connection {
		return errors.New("回退脚本、SQL 版本或数据库连接与计划不符")
	}
	in.RollbackChain = chain
	return nil
}

// Acquire the same registrations before the final precheck and keep them
// locked until the run, its snapshot and all plan items have been committed.
func (in *dispatchInputs) lockDatabases(ctx context.Context, tx *sql.Tx, p Project, items []PlanItem) error {
	var targets []string
	for _, it := range items {
		if it.TargetKind == execution.TargetDatabase {
			targets = append(targets, it.TargetKey)
		}
	}
	refs, err := lockDatabaseTargets(ctx, tx, p, targets)
	in.registrations = refs
	return err
}

func lockDatabaseTargets(ctx context.Context, tx *sql.Tx, p Project, targets []string) (dbconn.Revisions, error) {
	if len(targets) == 0 {
		return nil, nil
	}
	names := make([]string, 0, len(targets))
	for _, target := range targets {
		name, err := site.DatabaseName(p.Product, target)
		if err != nil {
			return nil, planChanged()
		}
		names = append(names, name)
	}
	refs, err := dbconn.Selected(ctx, tx, p.EnvID, names, true)
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		if refs[name].ID == "" {
			return nil, httpx.Rejection("当前环境没有登记计划中的数据库连接，请核对部署规划")
		}
	}
	return refs, nil
}
