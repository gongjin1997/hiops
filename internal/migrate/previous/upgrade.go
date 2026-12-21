package previous

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"hiops/internal/audit"
	"hiops/internal/upgrade"
)

// Options controls a one-time previous-version upgrade run (方案 10.1, P4-14).
type Options struct {
	BackupDir        string
	PreviousEnvFile  string
	PreviousYAMLFile string
	InstalledEnv     string
	InstalledAppID   string
	CredentialKey    string
	TargetDBURLFile  string
	TargetDBURLs     []string
	RunID            string
	// SaltHTTPClient optionally overrides the HTTP client used for Salt Minion
	// file relocation during Step 3 (defaults to the registered-endpoint outbound client).
	SaltHTTPClient *http.Client
	// BeforeStepHook and AfterStepHook are optional instrumentation hooks (used by crash-resume tests).
	BeforeStepHook func(step string) error
	AfterStepHook  func(step string) error
}

// StepResult captures execution state, timing, and structured summary for one upgrade step.
type StepResult struct {
	Step       string         `json:"step"`
	Status     string         `json:"status"`
	DurationMs int64          `json:"durationMs"`
	Resumed    bool           `json:"resumed,omitempty"`
	Summary    map[string]any `json:"summary,omitempty"`
	Error      string         `json:"error,omitempty"`
	UpdatedAt  time.Time      `json:"updatedAt"`
}

// ExportedTableSummary describes one exported retired/deleted table JSON file.
type ExportedTableSummary struct {
	Schema   string `json:"schema"`
	Table    string `json:"table"`
	Rows     int    `json:"rows"`
	FilePath string `json:"filePath"`
	SHA256   string `json:"sha256"`
}

// MigrationTiming records timing for a single schema migration applied during Step 2.
type MigrationTiming struct {
	Version    int    `json:"version"`
	Name       string `json:"name"`
	DurationMs int64  `json:"durationMs"`
}

// ChecksumReconcileEntry records a pre-v100 historical checksum reconciled during upgrade from a pre-refactor DB.
type ChecksumReconcileEntry struct {
	Version     int    `json:"version"`
	Name        string `json:"name"`
	OldChecksum string `json:"oldChecksum"`
	NewChecksum string `json:"newChecksum"`
}

// DiagnosticLists holds all six mandatory post-upgrade audit/remediation lists (P4-14).
type DiagnosticLists struct {
	UnconfirmedScripts      []map[string]any `json:"unconfirmedScripts"`
	ObjectStoresV2Backfill  []map[string]any `json:"objectStoresV2Backfill"`
	InvalidAPICallRules     []map[string]any `json:"invalidApiCallRules"`
	SendAPITemplatesReauth  []map[string]any `json:"sendApiTemplatesReauth"`
	NodesMissingSigningKey  []map[string]any `json:"nodesMissingSigningKey"`
	TargetDBLegacySQLTables []map[string]any `json:"targetDbLegacySqlTables"`
}

// ConfigMigrationSummary captures imported, draft-emitted, and discarded configuration keys.
type ConfigMigrationSummary struct {
	ImportedIntegrations   []string `json:"importedIntegrations"`
	ImportedSystemSettings []string `json:"importedSystemSettings"`
	ImportedAPICallRules   int      `json:"importedApiCallRules"`
	ImportedStackChecks    int      `json:"importedStackChecks"`
	ImportedStackCommands  int      `json:"importedStackCommands"`
	UnimportedStackItems   int      `json:"unimportedStackItems"`
	DraftConfigPath        string   `json:"draftConfigPath,omitempty"`
	DiscardedKeys          []string `json:"discardedKeys"`
}

// PermissionSummary captures RBAC verification stats after migration.
type PermissionSummary struct {
	BuiltinRoles       int            `json:"builtinRoles"`
	Users              int            `json:"users"`
	Bindings           int            `json:"bindings"`
	BindingsByRole     map[string]int `json:"bindingsByRole"`
	MembershipViewRows int            `json:"membershipViewRows"`
	DemoBindingsLeft   int            `json:"demoBindingsLeft"`
}

// VerificationSummary captures row-count comparisons and integrity checks.
type VerificationSummary struct {
	PreTableCounts            map[string]int `json:"preTableCounts"`
	PostTableCounts           map[string]int `json:"postTableCounts"`
	RemainingLegacyTables     []string       `json:"remainingLegacyTables"`
	RemainingLegacyEnvSchemas []string       `json:"remainingLegacyEnvSchemas"`
	IntegrityIssues           []string       `json:"integrityIssues"`
	Passed                    bool           `json:"passed"`
}

// SaltFileMoveResult captures the outcome of one Salt managed file relocation
// attempted during Step 3 (方案 10.1 步骤 7).
type SaltFileMoveResult struct {
	EnvironmentID     string `json:"environmentId"`
	AppID             string `json:"appId"`
	AssetID           string `json:"assetId"`
	MinionID          string `json:"minionId,omitempty"`
	SourcePath        string `json:"sourcePath"`
	DestinationPath   string `json:"destinationPath"`
	SHA256            string `json:"sha256,omitempty"`
	Mode              string `json:"mode,omitempty"`
	Owner             string `json:"owner,omitempty"`
	Group             string `json:"group,omitempty"`
	Status            string `json:"status"`
	AlreadyMigrated   bool   `json:"alreadyMigrated,omitempty"`
	RemovedLegacyCopy bool   `json:"removedLegacyCopy"`
	Error             string `json:"error,omitempty"`
}

// Report is the full structured upgrade report persisted as JSON and HTML.
type Report struct {
	RunID                     string                   `json:"runId"`
	StartedAt                 time.Time                `json:"startedAt"`
	FinishedAt                time.Time                `json:"finishedAt"`
	InstalledEnvironment      string                   `json:"installedEnvironment"`
	InstalledAppID            string                   `json:"installedAppId"`
	BackupDir                 string                   `json:"backupDir"`
	JSONReportPath            string                   `json:"jsonReportPath"`
	HTMLReportPath            string                   `json:"htmlReportPath"`
	Steps                     []StepResult             `json:"steps"`
	ExportedTables            []ExportedTableSummary   `json:"exportedTables"`
	ReconciledChecksums       []ChecksumReconcileEntry `json:"reconciledChecksums"`
	MigrationTimings          []MigrationTiming        `json:"migrationTimings"`
	V125AuditPartitionMs      int64                    `json:"v125AuditPartitionDurationMs"`
	DroppedRetiredTables      []string                 `json:"droppedRetiredTables"`
	SendAPITemplatesFlagged   int                      `json:"sendApiTemplatesFlagged"`
	SendAPIStepsFlagged       int                      `json:"sendApiStepsFlagged"`
	SaltFileRulesRewritten    int                      `json:"saltFileRulesRewritten"`
	SaltFilesMoved            int                      `json:"saltFilesMoved"`
	SaltFilesMoveFailed       int                      `json:"saltFilesMoveFailed"`
	SaltFileMoves             []SaltFileMoveResult     `json:"saltFileMoves"`
	UnsupportedKittingFlagged int                      `json:"unsupportedKittingFlagged"`
	NativeAssetsMigrated      int                      `json:"nativeAssetsMigrated"`
	DeletedLegacyBuiltins     int                      `json:"deletedLegacyBuiltins"`
	RetainedLegacyBuiltins    int                      `json:"retainedLegacyBuiltins"`
	ConfigMigration           ConfigMigrationSummary   `json:"configMigration"`
	Permissions               PermissionSummary        `json:"permissions"`
	Diagnostics               DiagnosticLists          `json:"diagnostics"`
	Leftovers                 []upgrade.LeftoverItem   `json:"leftovers"`
	Verification              VerificationSummary      `json:"verification"`
	Errors                    []string                 `json:"errors"`
}

type capturedLeftover struct {
	Migration     int            `json:"migration"`
	Category      string         `json:"category"`
	EnvironmentID string         `json:"environmentId"`
	Source        string         `json:"source"`
	ItemKey       string         `json:"itemKey"`
	Reason        string         `json:"reason"`
	Payload       map[string]any `json:"payload"`
}

type checkpointState struct {
	RunID                string                   `json:"runId"`
	StartedAt            time.Time                `json:"startedAt"`
	InstalledEnvironment string                   `json:"installedEnvironment"`
	InstalledAppID       string                   `json:"installedAppId"`
	CompletedSteps       map[string]StepResult    `json:"completedSteps"`
	PreTableCounts       map[string]int           `json:"preTableCounts"`
	ExportedTables       []ExportedTableSummary   `json:"exportedTables"`
	PendingLeftovers     []capturedLeftover       `json:"pendingLeftovers"`
	ReconciledChecksums  []ChecksumReconcileEntry `json:"reconciledChecksums"`
	MigrationTimings     []MigrationTiming        `json:"migrationTimings"`
	V125AuditPartitionMs int64                    `json:"v125AuditPartitionDurationMs"`
	DroppedRetiredTables []string                 `json:"droppedRetiredTables"`
	ReportSnapshot       *Report                  `json:"reportSnapshot,omitempty"`
}

const (
	stepExportDeleted  = "1_export_deleted_data"
	stepSchemaUpgrade  = "2_schema_upgrade"
	stepDataTransforms = "3_data_merge_and_transforms"
	stepCleanupBuiltin = "4_cleanup_builtin_data"
	stepVerifyPerms    = "5_verify_permissions"
	stepConfigMigrate  = "6_config_migration"
	stepDiagnostics    = "7_diagnostic_scan_and_target_db"
	stepVerifyReport   = "8_verify_and_report"
)

var orderedSteps = []string{
	stepExportDeleted,
	stepSchemaUpgrade,
	stepDataTransforms,
	stepCleanupBuiltin,
	stepVerifyPerms,
	stepConfigMigrate,
	stepDiagnostics,
	stepVerifyReport,
}

type runner struct {
	db     *sql.DB
	opts   Options
	state  *checkpointState
	report *Report
}

// Run executes the checkpointed, resumable 8-step upgrade from a previous version (方案 10.1).
func Run(ctx context.Context, db *sql.DB, opts Options) (*Report, error) {
	if db == nil {
		return nil, errors.New("数据库句柄不能为空")
	}
	opts.BackupDir = strings.TrimSpace(opts.BackupDir)
	if opts.BackupDir == "" {
		return nil, errors.New("执行 --upgrade-from-previous 时必须指定 --backup-dir 备份与报告目录")
	}
	if err := os.MkdirAll(opts.BackupDir, 0700); err != nil {
		return nil, fmt.Errorf("创建备份与报告目录失败: %w", err)
	}
	if strings.TrimSpace(opts.InstalledEnv) == "" {
		opts.InstalledEnv = "main"
	}
	if strings.TrimSpace(opts.InstalledAppID) == "" {
		opts.InstalledAppID = "hiops"
	}

	state, err := loadOrInitCheckpoint(opts)
	if err != nil {
		return nil, err
	}
	report := &Report{
		RunID:                state.RunID,
		StartedAt:            state.StartedAt,
		InstalledEnvironment: state.InstalledEnvironment,
		InstalledAppID:       state.InstalledAppID,
		BackupDir:            opts.BackupDir,
		JSONReportPath:       filepath.Join(opts.BackupDir, "upgrade-report.json"),
		HTMLReportPath:       filepath.Join(opts.BackupDir, "upgrade-report.html"),
		ExportedTables:       state.ExportedTables,
		ReconciledChecksums:  state.ReconciledChecksums,
		MigrationTimings:     state.MigrationTimings,
		V125AuditPartitionMs: state.V125AuditPartitionMs,
		DroppedRetiredTables: state.DroppedRetiredTables,
		SaltFileMoves:        []SaltFileMoveResult{},
		ConfigMigration: ConfigMigrationSummary{
			ImportedIntegrations:   []string{},
			ImportedSystemSettings: []string{},
			DiscardedKeys:          []string{},
		},
		Permissions: PermissionSummary{BindingsByRole: map[string]int{}},
		Diagnostics: DiagnosticLists{
			UnconfirmedScripts:      []map[string]any{},
			ObjectStoresV2Backfill:  []map[string]any{},
			InvalidAPICallRules:     []map[string]any{},
			SendAPITemplatesReauth:  []map[string]any{},
			NodesMissingSigningKey:  []map[string]any{},
			TargetDBLegacySQLTables: []map[string]any{},
		},
		Leftovers: []upgrade.LeftoverItem{},
		Verification: VerificationSummary{
			PreTableCounts:            state.PreTableCounts,
			PostTableCounts:           map[string]int{},
			RemainingLegacyTables:     []string{},
			RemainingLegacyEnvSchemas: []string{},
			IntegrityIssues:           []string{},
		},
		Errors: []string{},
	}
	if state.ReportSnapshot != nil {
		report.SendAPITemplatesFlagged = state.ReportSnapshot.SendAPITemplatesFlagged
		report.SendAPIStepsFlagged = state.ReportSnapshot.SendAPIStepsFlagged
		report.SaltFileRulesRewritten = state.ReportSnapshot.SaltFileRulesRewritten
		report.SaltFilesMoved = state.ReportSnapshot.SaltFilesMoved
		report.SaltFilesMoveFailed = state.ReportSnapshot.SaltFilesMoveFailed
		if len(state.ReportSnapshot.SaltFileMoves) > 0 {
			report.SaltFileMoves = append([]SaltFileMoveResult(nil), state.ReportSnapshot.SaltFileMoves...)
		}
		report.UnsupportedKittingFlagged = state.ReportSnapshot.UnsupportedKittingFlagged
		report.NativeAssetsMigrated = state.ReportSnapshot.NativeAssetsMigrated
		report.DeletedLegacyBuiltins = state.ReportSnapshot.DeletedLegacyBuiltins
		report.RetainedLegacyBuiltins = state.ReportSnapshot.RetainedLegacyBuiltins
		if len(state.ReportSnapshot.ConfigMigration.ImportedIntegrations) > 0 ||
			len(state.ReportSnapshot.ConfigMigration.ImportedSystemSettings) > 0 ||
			len(state.ReportSnapshot.ConfigMigration.DiscardedKeys) > 0 ||
			state.ReportSnapshot.ConfigMigration.DraftConfigPath != "" {
			report.ConfigMigration = state.ReportSnapshot.ConfigMigration
		}
		if state.ReportSnapshot.Permissions.BuiltinRoles > 0 {
			report.Permissions = state.ReportSnapshot.Permissions
		}
	}

	r := &runner{db: db, opts: opts, state: state, report: report}
	stepFuncs := map[string]func(context.Context) (map[string]any, error){
		stepExportDeleted:  r.stepExportDeletedData,
		stepSchemaUpgrade:  r.stepSchemaUpgrade,
		stepDataTransforms: r.stepDataTransforms,
		stepCleanupBuiltin: r.stepCleanupBuiltinData,
		stepVerifyPerms:    r.stepVerifyPermissions,
		stepConfigMigrate:  r.stepConfigMigration,
		stepDiagnostics:    r.stepDiagnosticsAndTargetDB,
		stepVerifyReport:   r.stepVerifyAndReport,
	}

	for _, stepName := range orderedSteps {
		// v99 has no checkpoint table until the schema upgrade. Also fill the
		// missing export on resumes from a build that only kept its file record.
		if stepName == stepDataTransforms {
			if err := r.mirrorExportCheckpoint(ctx); err != nil {
				return r.report, fmt.Errorf("补记数据导出断点失败: %w", err)
			}
		}
		// Step 8 (verify_and_report) always re-runs if invoked on a completed DB to refresh report/checks,
		// while steps 1..7 skip cleanly when already completed in the checkpoint.
		if prev, done := r.state.CompletedSteps[stepName]; done && prev.Status == "completed" && stepName != stepVerifyReport {
			resumed := prev
			resumed.Resumed = true
			r.report.Steps = append(r.report.Steps, resumed)
			continue
		}
		if r.opts.BeforeStepHook != nil {
			if err := r.opts.BeforeStepHook(stepName); err != nil {
				return r.report, fmt.Errorf("升级步骤 %s 前置中断: %w", stepName, err)
			}
		}
		r.recordDBCheckpoint(ctx, stepName, "running", nil, 0, "")
		start := time.Now()
		summary, err := stepFuncs[stepName](ctx)
		durMs := time.Since(start).Milliseconds()
		res := StepResult{
			Step:       stepName,
			DurationMs: durMs,
			Summary:    summary,
			UpdatedAt:  time.Now().UTC(),
		}
		res.Status = "completed"
		if err != nil {
			res.Status = "failed"
			res.Error = err.Error()
			r.report.Errors = append(r.report.Errors, fmt.Sprintf("%s: %v", stepName, err))
		}
		r.report.Steps = append(r.report.Steps, res)
		if stepName == stepVerifyReport && summary != nil {
			r.report.FinishedAt = res.UpdatedAt
			if writeErr := r.writeReports(); writeErr != nil {
				err = errors.Join(err, fmt.Errorf("写入升级报告失败: %w", writeErr))
				res.Status = "failed"
				res.Error = err.Error()
				r.report.Steps[len(r.report.Steps)-1] = res
				r.report.Errors = append(r.report.Errors, fmt.Sprintf("%s: %v", stepName, writeErr))
			}
		}
		if err != nil {
			delete(r.state.CompletedSteps, stepName)
			r.recordDBCheckpoint(ctx, stepName, "failed", summary, durMs, err.Error())
			_ = r.saveCheckpoint()
			return r.report, fmt.Errorf("升级步骤 %s 失败: %w", stepName, err)
		}
		r.state.CompletedSteps[stepName] = res
		r.syncReportToState()
		r.recordDBCheckpoint(ctx, stepName, "completed", summary, durMs, "")
		if err := r.saveCheckpoint(); err != nil {
			return r.report, fmt.Errorf("保存升级断点失败: %w", err)
		}
		if r.opts.AfterStepHook != nil {
			if err := r.opts.AfterStepHook(stepName); err != nil {
				return r.report, fmt.Errorf("升级步骤 %s 后置中断: %w", stepName, err)
			}
		}
	}

	return r.report, nil
}

func (r *runner) syncReportToState() {
	r.state.ExportedTables = r.report.ExportedTables
	r.state.ReconciledChecksums = r.report.ReconciledChecksums
	r.state.MigrationTimings = r.report.MigrationTimings
	r.state.V125AuditPartitionMs = r.report.V125AuditPartitionMs
	r.state.DroppedRetiredTables = r.report.DroppedRetiredTables
	snap := *r.report
	r.state.ReportSnapshot = &snap
}

func loadOrInitCheckpoint(opts Options) (*checkpointState, error) {
	cpPath := filepath.Join(opts.BackupDir, "checkpoint.json")
	if raw, err := os.ReadFile(cpPath); err == nil {
		var st checkpointState
		if err := json.Unmarshal(raw, &st); err != nil {
			return nil, fmt.Errorf("解析已有升级断点文件失败 (%s): %w", cpPath, err)
		}
		if st.CompletedSteps == nil {
			st.CompletedSteps = map[string]StepResult{}
		}
		if st.PreTableCounts == nil {
			st.PreTableCounts = map[string]int{}
		}
		if opts.RunID != "" && st.RunID != "" && st.RunID != opts.RunID {
			return nil, fmt.Errorf("备份目录已有未完成或历史升级任务 %s，与指定 --run-id %s 不一致", st.RunID, opts.RunID)
		}
		if st.InstalledEnvironment == "" {
			st.InstalledEnvironment = opts.InstalledEnv
		}
		if st.InstalledAppID == "" {
			st.InstalledAppID = opts.InstalledAppID
		}
		return &st, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	runID := strings.TrimSpace(opts.RunID)
	if runID == "" {
		var b [6]byte
		_, _ = rand.Read(b[:])
		runID = "upg-" + time.Now().UTC().Format("20060102T150405Z") + "-" + hex.EncodeToString(b[:])
	}
	return &checkpointState{
		RunID:                runID,
		StartedAt:            time.Now().UTC(),
		InstalledEnvironment: opts.InstalledEnv,
		InstalledAppID:       opts.InstalledAppID,
		CompletedSteps:       map[string]StepResult{},
		PreTableCounts:       map[string]int{},
		ExportedTables:       []ExportedTableSummary{},
		PendingLeftovers:     []capturedLeftover{},
		ReconciledChecksums:  []ChecksumReconcileEntry{},
		MigrationTimings:     []MigrationTiming{},
		DroppedRetiredTables: []string{},
	}, nil
}

func (r *runner) saveCheckpoint() error {
	raw, err := json.MarshalIndent(r.state, "", "  ")
	if err != nil {
		return err
	}
	cpPath := filepath.Join(r.opts.BackupDir, "checkpoint.json")
	tmpPath := cpPath + ".tmp"
	if err := os.WriteFile(tmpPath, raw, 0600); err != nil {
		return err
	}
	return os.Rename(tmpPath, cpPath)
}

func (r *runner) mirrorExportCheckpoint(ctx context.Context) error {
	export := r.state.CompletedSteps[stepExportDeleted]
	summary, err := json.Marshal(export.Summary)
	if err != nil {
		return err
	}
	_, err = r.db.ExecContext(ctx, `INSERT INTO upgrade_migration_checkpoints(run_id, step, status, summary, duration_ms, updated_at)
 VALUES($1,$2,'completed',$3::jsonb,$4,$5) ON CONFLICT (run_id, step) DO NOTHING`,
		r.state.RunID, stepExportDeleted, string(summary), export.DurationMs, export.UpdatedAt)
	return err
}

func (r *runner) recordDBCheckpoint(ctx context.Context, step, status string, summary map[string]any, durMs int64, errMsg string) {
	var exists bool
	if err := r.db.QueryRowContext(ctx, `SELECT to_regclass('upgrade_migration_checkpoints') IS NOT NULL`).Scan(&exists); err != nil || !exists {
		return
	}
	if summary == nil {
		summary = map[string]any{}
	}
	raw, _ := json.Marshal(summary)
	_, _ = r.db.ExecContext(ctx, `INSERT INTO upgrade_migration_checkpoints(run_id, step, status, summary, duration_ms, error_message, updated_at)
 VALUES($1,$2,$3,$4::jsonb,$5,$6,now())
 ON CONFLICT (run_id, step) DO UPDATE
 SET status=EXCLUDED.status, summary=EXCLUDED.summary, duration_ms=EXCLUDED.duration_ms, error_message=EXCLUDED.error_message, updated_at=now()`,
		r.state.RunID, step, status, string(raw), durMs, errMsg)
}

func (r *runner) ensureAuditReady(ctx context.Context) {
	_ = audit.InitAuditStorage(ctx, r.db)
}

type envNamespaceEntry struct {
	EnvID     string
	Namespace string
}

func listRegisteredEnvSchemas(ctx context.Context, db *sql.DB) ([]envNamespaceEntry, error) {
	var hasNew, hasOld bool
	if err := db.QueryRowContext(ctx, `SELECT to_regclass('env_storages') IS NOT NULL, to_regclass('liveops_environment_storage') IS NOT NULL`).Scan(&hasNew, &hasOld); err != nil {
		return nil, err
	}
	table := ""
	switch {
	case hasNew:
		table = "env_storages"
	case hasOld:
		table = "liveops_environment_storage"
	default:
		return nil, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT environment_id, namespace FROM `+table+` ORDER BY environment_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []envNamespaceEntry
	for rows.Next() {
		var e envNamespaceEntry
		if err := rows.Scan(&e.EnvID, &e.Namespace); err != nil {
			return nil, err
		}
		var nsExists bool
		if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_namespace WHERE nspname=$1)`, e.Namespace).Scan(&nsExists); err != nil {
			return nil, err
		}
		if nsExists {
			out = append(out, e)
		}
	}
	return out, rows.Err()
}
