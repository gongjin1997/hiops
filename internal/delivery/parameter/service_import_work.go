package parameter

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

//go:embed service_parameter_import_work.sql
var ParameterImportWorkSchema string

func parameterSourceBinding(opts wire.Options) string {
	var source []string
	switch {
	case opts.VersionSourceDir != "":
		source = []string{"file", opts.VersionSourceDir}
	case opts.Storage.IsNative():
		source = []string{"native", opts.ParameterImport.Application, parameterSourceBucket(opts)}
	default:
		source = []string{httpx.LegacyStoreType, opts.Storage.Endpoint, parameterSourceBucket(opts), opts.Storage.AccessKey}
	}
	if opts.ParameterImportSourceID != "" {
		source = append(source, opts.ParameterImportSourceID)
	}
	data, _ := json.Marshal(source)
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func parameterSourceBucket(opts wire.Options) string {
	if opts.VersionSourceBucket == "" {
		return opts.Storage.DefaultBucket
	}
	return opts.VersionSourceBucket
}

const (
	parameterImportReadTimeout = 3 * time.Minute
	parameterImportLease       = 4 * time.Minute
)

type parameterImportWork struct {
	id                           int64
	project, version, file, user string
	environment, app, source     string
	lease                        string
}

// ProcessParameterImport leases a project head, downloads and parses it
// without a database transaction, and commits its rows and receipt together.
func ProcessParameterImport(ctx context.Context, db *sql.DB, opts wire.Options) (bool, error) {
	opts = opts.Resolved(ctx)
	if !opts.ParameterImport.Bound() {
		return false, errors.New("未绑定服务参数导入环境")
	}
	job, reject, err := claimParameterImport(ctx, db, opts)
	if err != nil || job.id == 0 {
		return false, err
	}
	var rows []wire.Object
	if reject == nil {
		read, cancel := context.WithTimeout(ctx, parameterImportReadTimeout)
		rows, reject = readParameterFileFrom(read, opts, job.file, opts.ParameterImportSourceID)
		cancel()
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	return finishParameterImport(ctx, db, opts, job, rows, reject)
}

func claimParameterImport(ctx context.Context, db *sql.DB, opts wire.Options) (parameterImportWork, error, error) {
	var job parameterImportWork
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return job, nil, err
	}
	defer tx.Rollback()
	err = tx.QueryRowContext(ctx, `SELECT q.id,q.project,q.version,q.file_path,q.actor,
 COALESCE(q.environment,''),COALESCE(q.application,''),COALESCE(q.source_binding,'')
 FROM `+store.LegacyTablePrefix+`service_parameter_import_work q
 WHERE q.is_head AND (q.lease IS NULL OR (q.lease IS NOT NULL AND q.expires<=statement_timestamp()))
 ORDER BY q.id LIMIT 1 FOR UPDATE OF q SKIP LOCKED`).Scan(
		&job.id, &job.project, &job.version, &job.file, &job.user, &job.environment, &job.app, &job.source)
	if errors.Is(err, sql.ErrNoRows) {
		return job, nil, nil
	}
	if err != nil {
		return job, nil, err
	}
	// Already accepted v80 work contains the project, version, file and actor.
	// Its first upgraded claim binds the current trusted configuration of this
	// physical namespace. Subsequent attempts keep that binding.
	if job.environment == "" {
		job.environment, job.app, job.source = opts.ParameterImport.Environment, opts.ParameterImport.Application, parameterSourceBinding(opts)
	}
	job.lease = rand.Text()
	_, err = tx.ExecContext(ctx, `UPDATE `+store.LegacyTablePrefix+`service_parameter_import_work
 SET environment=$2,application=$3,source_binding=$4,lease=$5,expires=clock_timestamp()+$6*interval '1 millisecond'
 WHERE id=$1`, job.id, job.environment, job.app, job.source, job.lease, parameterImportLease.Milliseconds())
	if err != nil {
		return job, nil, err
	}
	var actual, prep string
	err = tx.QueryRowContext(ctx, `SELECT p.version,COALESCE(d.deploy_preparation,'') FROM legacy_deploy_project p
 LEFT JOIN legacy_deploy_progress d ON d.id=p.id WHERE p.id=$1`, job.project).Scan(&actual, &prep)
	if err != nil {
		return job, nil, err
	}
	_, stage, reject := decodeParameterStage(prep)
	if reject == nil {
		reject = job.bindingError(opts, actual)
	}
	if reject == nil && pendingParameterImport(stage, job.file) == nil {
		reject = wire.RuleArgumentError("工程导入记录已变更")
	}
	if reject == nil {
		allowed, e := opts.ParameterImport.Authorize(ctx, tx, job.user, false)
		if e != nil {
			return job, nil, e
		}
		if !allowed {
			reject = wire.RuleArgumentError("当前账号没有服务参数导入权限")
		}
	}
	return job, reject, tx.Commit()
}

func (job parameterImportWork) bindingError(opts wire.Options, actual string) error {
	if job.environment != opts.ParameterImport.Environment || job.app != opts.ParameterImport.Application || job.source != parameterSourceBinding(opts) {
		return wire.RuleArgumentError("工程服务参数的环境、应用或文件源已变更")
	}
	if job.user == "" {
		return wire.RuleArgumentError("缺少原导入操作者")
	}
	if job.version != actual {
		return wire.RuleArgumentError("工程版本已变更")
	}
	file, err := NormalizeParameterFile(job.version, job.file)
	if err != nil || file != job.file {
		return wire.RuleArgumentError("服务参数文件不属于受理的工程版本")
	}
	return nil
}

func pendingParameterImport(stage wire.Object, file string) wire.Object {
	list, _ := stage["serviceParameterList"].([]any)
	for _, v := range list {
		item := wire.AsObject(v)
		if wire.Str(item["filePath"]) == file && wire.Str(item["status"]) == "inImport" {
			return item
		}
	}
	return nil
}

func finishParameterImport(ctx context.Context, db *sql.DB, opts wire.Options, job parameterImportWork, rows []wire.Object, reject error) (bool, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	// Match the authorization and project-before-progress order of admission.
	if reject == nil {
		allowed, e := opts.ParameterImport.Authorize(ctx, tx, job.user, true)
		if e != nil {
			return false, e
		}
		if !allowed {
			reject = wire.RuleArgumentError("当前账号没有服务参数导入权限")
		}
	}
	if err = preparation.Lock(ctx, tx, "service-project/"+job.project); err != nil {
		return false, err
	}
	var version string
	err = tx.QueryRowContext(ctx, "SELECT version FROM legacy_deploy_project WHERE id=$1 FOR SHARE", job.project).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	prep, stage, err := ParameterStage(tx, ctx, job.project)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	// Delete under the exact unexpired lease. The transaction restores the row
	// if parameter writes or the stage receipt cannot commit.
	deleted, err := tx.ExecContext(ctx, `DELETE FROM `+store.LegacyTablePrefix+`service_parameter_import_work
 WHERE id=$1 AND project=$2 AND version=$3 AND file_path=$4 AND actor=$5 AND environment=$6 AND application=$7 AND source_binding=$8
 AND is_head AND lease=$9 AND expires>clock_timestamp()`, job.id, job.project, job.version, job.file, job.user, job.environment, job.app, job.source, job.lease)
	if err != nil {
		return false, err
	}
	n, err := deleted.RowsAffected()
	if err != nil || n == 0 {
		return false, err
	}
	item := pendingParameterImport(stage, job.file)
	if item == nil {
		return true, tx.Commit()
	}
	if bound := job.bindingError(opts, version); bound != nil {
		reject = bound
	}
	var changes []wire.Object
	if reject == nil {
		if _, err = tx.ExecContext(ctx, "SAVEPOINT param_file"); err != nil {
			return false, err
		}
		r, _ := http.NewRequestWithContext(ctx, http.MethodPost, ServiceParameterImportPath, nil)
		r.Header.Set("userid", job.user)
		changes, reject = StoreFileParameters(wire.Service{DB: db, CredentialKey: opts.CredentialKey}, tx, r, rows)
		if reject != nil {
			var rejected wire.RuleArgumentError
			if !errors.As(reject, &rejected) {
				return false, reject
			}
			if _, err = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT param_file"); err != nil {
				return false, err
			}
		}
	}
	item["status"] = "success"
	if reject != nil {
		item["status"] = "fail"
	}
	item["message"] = parameterImportMessage(len(rows), len(changes), reject)
	merged, _ := stage["serviceParameterUpdate"].([]any)
	if merged == nil {
		merged = []any{}
	}
	for _, row := range changes {
		merged = append(merged, row)
	}
	stage["serviceParameterUpdate"] = merged
	if err = WriteParameterStage(tx, ctx, job.project, job.user, prep); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// ParameterImportWork represents a leased service-parameter import task.
type ParameterImportWork struct {
	work parameterImportWork
}

func (w ParameterImportWork) ID() int64       { return w.work.id }
func (w ParameterImportWork) Project() string { return w.work.project }
func (w ParameterImportWork) File() string    { return w.work.file }
func (w ParameterImportWork) User() string    { return w.work.user }
func (w ParameterImportWork) Lease() string   { return w.work.lease }

func ClaimParameterImport(ctx context.Context, db *sql.DB, opts wire.Options) (ParameterImportWork, error, error) {
	job, reject, err := claimParameterImport(ctx, db, opts)
	return ParameterImportWork{work: job}, reject, err
}

func FinishParameterImport(ctx context.Context, db *sql.DB, opts wire.Options, job ParameterImportWork, rows []wire.Object, reject error) (bool, error) {
	return finishParameterImport(ctx, db, opts, job.work, rows, reject)
}
