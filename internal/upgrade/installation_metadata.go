package upgrade

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"hiops/internal/httpx"
)

const (
	// VersionUnrecordedLabel is the explicit Chinese label shown when historical
	// installation records do not carry a recoverable product version.
	VersionUnrecordedLabel = "未记录"

	// DescFirstInstall is the canonical E06 description for the initial platform installation.
	DescFirstInstall = "平台首次安装"

	VersionSourceRelease      = "release"
	VersionSourceInstallation = "installation"
	VersionSourceRuntime      = "runtime"
	VersionSourceUnrecorded   = "unrecorded"

	RecordKindInstallation = "installation"
	RecordKindUpgrade      = "upgrade"

	EventTypeFirstInstall = "first_install"
	EventTypeUpgrade      = "upgrade"
	EventTypeRollback     = "rollback"
	EventTypeInstall      = "install"

	legacyInstallDescription = "Go 服务已启动并连接业务库"
	legacyUpgradeSuccessMsg  = "新 Go 进程已就绪并登记实际安装"
)

var (
	syntheticBuildPattern = regexp.MustCompile(`^Go [0-9]+\+[0-9a-fA-F]{12}$`)
	productVersionPattern = regexp.MustCompile(`^v?(0|[1-9][0-9]{0,4})(\.(0|[1-9][0-9]{0,4})){1,3}(-[A-Za-z0-9.-]{1,32})?$`)
	persistedBuildPattern = regexp.MustCompile(`^([^\s()]{1,64}) \((Go [0-9]+\+[0-9a-fA-F]{12})\)$`)

	exeDigestOnce  sync.Once
	exeDigestValue string
)

// NormalizeProductVersion validates and normalizes a product version string.
// Unstamped development markers ("dev", "(devel)", "unknown") and synthetic
// build identifiers ("Go 177+a0b9b3413eec") return empty string.
func NormalizeProductVersion(raw string) string {
	if strings.ContainsAny(raw, "\r\n\t\x00") {
		return ""
	}
	v := strings.TrimSpace(raw)
	if v == "" {
		return ""
	}
	switch strings.ToLower(v) {
	case "dev", "devel", "(devel)", "unknown", "none", "unrecorded":
		return ""
	}
	if v == VersionUnrecordedLabel || syntheticBuildPattern.MatchString(v) {
		return ""
	}
	if !productVersionPattern.MatchString(v) {
		return ""
	}
	return v
}

// FormatBuildIdentifier produces the separated Go build identifier for an installed binary.
func FormatBuildIdentifier(schemaVersion int, digest string) string {
	d := strings.ToLower(strings.TrimSpace(digest))
	if schemaVersion <= 0 || len(d) < 12 {
		return ""
	}
	return fmt.Sprintf("Go %d+%s", schemaVersion, d[:12])
}

func parseInstallBuildColumn(rawBuild string, schemaVersion int, digest string) (productVersion, buildVersion string) {
	raw := strings.TrimSpace(rawBuild)
	if m := persistedBuildPattern.FindStringSubmatch(raw); len(m) == 3 {
		if pv := NormalizeProductVersion(m[1]); pv != "" {
			return pv, m[2]
		}
		return "", m[2]
	}
	if syntheticBuildPattern.MatchString(raw) {
		return "", raw
	}
	if pv := NormalizeProductVersion(raw); pv != "" {
		return pv, FormatBuildIdentifier(schemaVersion, digest)
	}
	if raw != "" {
		return "", raw
	}
	return "", FormatBuildIdentifier(schemaVersion, digest)
}

func hashExecutableFile() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	f, err := os.Open(exe)
	if err != nil {
		return "", err
	}
	defer f.Close()
	sum := sha256.New()
	if _, err = io.Copy(sum, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

func processExecutableDigest() string {
	exeDigestOnce.Do(func() {
		if d, err := hashExecutableFile(); err == nil && digestSyntax.MatchString(d) {
			exeDigestValue = d
		}
	})
	return exeDigestValue
}

func (s *Service) evidencedRunningVersion() string {
	if s != nil && s.RunningVersion != nil {
		return NormalizeProductVersion(s.RunningVersion())
	}
	ver, _ := httpx.RuntimeBuildInfo()
	return NormalizeProductVersion(ver)
}

func (s *Service) evidencedRunningDigest() string {
	if s != nil && s.RunningDigest != nil {
		d := strings.ToLower(strings.TrimSpace(s.RunningDigest()))
		if digestSyntax.MatchString(d) {
			return d
		}
		return ""
	}
	return processExecutableDigest()
}

type rawHistoryRow struct {
	Canceled              bool
	RowKind               string
	ID                    string
	Sort                  int64
	BeginTime             time.Time
	EndTime               sql.NullTime
	UpdateTime            time.Time
	SchemaVersion         int
	BinaryDigest          string
	RawBuildVersion       string
	RawVersion            string
	RawStatus             string
	RawStage              string
	RawMessage            string
	UserID                string
	InstallationID        string
	InstallBuildVersion   string
	InstallDigest         string
	InstallSchemaVersion  int
	IsFirst               bool
	IsRollback            bool
	LinkedVersion         string
	MatchedReleaseVersion string
}

type resolvedHistoryRecord struct {
	Canceled        bool
	Attempt         Release
	ID              string
	Sort            int64
	RecordKind      string
	EventType       string
	Version         string
	ProductVersion  string
	VersionRecorded bool
	VersionSource   string
	BuildVersion    string
	BinaryDigest    string
	SchemaVersion   int
	V1Status        string
	V1Stage         string
	LegacyStatus    string
	LegacyStage     string
	StageNum        int
	ExecutionStatus string
	Description     string
	UserID          string
	BeginTime       time.Time
	EndTime         sql.NullTime
	UpdateTime      time.Time
	CanConfirm      bool
	CanClear        bool
	InstallLogText  string
}

func resolveHistoryRow(raw rawHistoryRow, currentSchema int, runningVersion, runningDigest string) resolvedHistoryRecord {
	if raw.RowKind == RecordKindUpgrade {
		return resolveUpgradeRow(raw)
	}
	return resolveInstallRow(raw, currentSchema, runningVersion, runningDigest)
}

func resolveInstallRow(raw rawHistoryRow, currentSchema int, runningVersion, runningDigest string) resolvedHistoryRecord {
	persistedVer, buildVer := parseInstallBuildColumn(raw.RawBuildVersion, raw.SchemaVersion, raw.BinaryDigest)
	if buildVer == "" {
		buildVer = FormatBuildIdentifier(raw.SchemaVersion, raw.BinaryDigest)
	}

	productVer := ""
	versionSource := VersionSourceUnrecorded
	if v := NormalizeProductVersion(raw.LinkedVersion); v != "" {
		productVer = v
		versionSource = VersionSourceRelease
	} else if persistedVer != "" {
		productVer = persistedVer
		versionSource = VersionSourceInstallation
	} else if v := NormalizeProductVersion(raw.MatchedReleaseVersion); v != "" {
		productVer = v
		versionSource = VersionSourceRelease
	} else if runningVersion != "" && runningDigest != "" && raw.BinaryDigest == runningDigest && raw.SchemaVersion == currentSchema {
		productVer = runningVersion
		versionSource = VersionSourceRuntime
	}

	recorded := productVer != ""
	displayVer := productVer
	if !recorded {
		displayVer = VersionUnrecordedLabel
	}

	var eventType, desc string
	switch {
	case strings.TrimSpace(raw.LinkedVersion) != "":
		eventType = EventTypeUpgrade
		if recorded {
			desc = "升级到 " + productVer
		} else {
			desc = "平台升级完成"
		}
	case raw.IsFirst:
		eventType = EventTypeFirstInstall
		desc = DescFirstInstall
	case raw.IsRollback:
		eventType = EventTypeRollback
		if recorded {
			desc = "回退到 " + productVer
		} else {
			desc = "回退到先前安装（产品版本未记录）"
		}
	default:
		eventType = EventTypeInstall
		if recorded {
			desc = "升级到 " + productVer
		} else {
			desc = "平台程序更新（产品版本未记录）"
		}
	}

	var logText string
	if recorded {
		logText = fmt.Sprintf("%s（产品版本 %s，构建号 %s，数据库结构版本 V%d，程序摘要 %s）", desc, productVer, buildVer, raw.SchemaVersion, raw.BinaryDigest)
	} else {
		logText = fmt.Sprintf("%s（产品版本未记录，构建号 %s，数据库结构版本 V%d，程序摘要 %s）", desc, buildVer, raw.SchemaVersion, raw.BinaryDigest)
	}

	return resolvedHistoryRecord{
		ID:              raw.ID,
		Sort:            raw.Sort,
		RecordKind:      RecordKindInstallation,
		EventType:       eventType,
		Version:         displayVer,
		ProductVersion:  productVer,
		VersionRecorded: recorded,
		VersionSource:   versionSource,
		BuildVersion:    buildVer,
		BinaryDigest:    raw.BinaryDigest,
		SchemaVersion:   raw.SchemaVersion,
		V1Status:        "success",
		V1Stage:         "end",
		LegacyStatus:    "success",
		LegacyStage:     "end",
		StageNum:        15,
		ExecutionStatus: "success",
		Description:     desc,
		UserID:          "system",
		BeginTime:       raw.BeginTime.UTC(),
		EndTime:         sql.NullTime{Time: raw.BeginTime.UTC(), Valid: true},
		UpdateTime:      raw.BeginTime.UTC(),
		CanConfirm:      false,
		CanClear:        true,
		InstallLogText:  logText,
	}
}

func resolveUpgradeRow(raw rawHistoryRow) resolvedHistoryRecord {
	productVer := NormalizeProductVersion(raw.RawVersion)
	if productVer == "" {
		productVer = strings.TrimSpace(raw.RawVersion)
	}
	recorded := productVer != ""
	displayVer := productVer
	versionSource := VersionSourceRelease
	if !recorded {
		displayVer = VersionUnrecordedLabel
		versionSource = VersionSourceUnrecorded
	}

	buildVer := ""
	if strings.TrimSpace(raw.InstallationID) != "" {
		_, buildVer = parseInstallBuildColumn(raw.InstallBuildVersion, raw.InstallSchemaVersion, raw.InstallDigest)
		if buildVer == "" {
			buildVer = FormatBuildIdentifier(raw.SchemaVersion, raw.BinaryDigest)
		}
	}

	desc := strings.TrimSpace(raw.RawMessage)
	if raw.RawStatus == "success" {
		if recorded && (desc == "" || desc == legacyUpgradeSuccessMsg || desc == legacyInstallDescription) {
			desc = "升级到 " + productVer
		}
	}

	legacyStatus := raw.RawStatus
	if raw.RawStatus == "waiting" || raw.RawStatus == "queued" {
		legacyStatus = "running"
	}
	legacyStage, stageNum := "end", 15
	switch raw.RawStage {
	case "manualConfirm":
		legacyStage, stageNum = httpx.LegacyUpgradeStageCheck, 7
	case "install":
		legacyStage, stageNum = httpx.LegacyUpgradeStageStart, 8
	}

	endTime := raw.EndTime
	if endTime.Valid {
		endTime.Time = endTime.Time.UTC()
	}

	return resolvedHistoryRecord{
		ID:              raw.ID,
		Sort:            raw.Sort,
		RecordKind:      RecordKindUpgrade,
		Canceled:        raw.Canceled,
		EventType:       EventTypeUpgrade,
		Version:         displayVer,
		ProductVersion:  productVer,
		VersionRecorded: recorded,
		VersionSource:   versionSource,
		BuildVersion:    buildVer,
		BinaryDigest:    raw.BinaryDigest,
		SchemaVersion:   raw.SchemaVersion,
		V1Status:        raw.RawStatus,
		V1Stage:         raw.RawStage,
		LegacyStatus:    legacyStatus,
		LegacyStage:     legacyStage,
		StageNum:        stageNum,
		ExecutionStatus: raw.RawStatus,
		Description:     desc,
		UserID:          raw.UserID,
		BeginTime:       raw.BeginTime.UTC(),
		EndTime:         endTime,
		UpdateTime:      raw.UpdateTime.UTC(),
		CanConfirm:      raw.RawStage == "manualConfirm" && raw.RawStatus == "waiting",
		CanClear:        raw.RawStatus == "success" || raw.RawStatus == "fail",
	}
}

func (rec resolvedHistoryRecord) toV1HistoryItem() map[string]any {
	item := map[string]any{
		"canceled":        rec.Canceled,
		"id":              rec.ID,
		"recordKind":      rec.RecordKind,
		"eventType":       rec.EventType,
		"version":         rec.Version,
		"productVersion":  rec.ProductVersion,
		"versionRecorded": rec.VersionRecorded,
		"versionSource":   rec.VersionSource,
		"buildVersion":    rec.BuildVersion,
		"status":          rec.V1Status,
		"stage":           rec.V1Stage,
		"schemaVersion":   rec.SchemaVersion,
		"binaryDigest":    rec.BinaryDigest,
		"message":         rec.Description,
		"canConfirm":      rec.CanConfirm,
		"canClear":        rec.CanClear,
		"createdAt":       rec.BeginTime,
	}
	if rec.EndTime.Valid {
		item["finishedAt"] = rec.EndTime.Time
	}
	return item
}

func (rec resolvedHistoryRecord) toDetailOrLegacyInfo() map[string]any {
	var endVal any
	if rec.EndTime.Valid {
		endVal = rec.EndTime.Time
	}
	info := map[string]any{
		"canceled":                       rec.Canceled,
		"id":                             rec.ID,
		"sort":                           rec.Sort,
		"recordKind":                     rec.RecordKind,
		"eventType":                      rec.EventType,
		"version":                        rec.Version,
		"kittingVersion":                 rec.Version,
		"productVersion":                 rec.ProductVersion,
		"versionRecorded":                rec.VersionRecorded,
		"versionSource":                  rec.VersionSource,
		"buildVersion":                   rec.BuildVersion,
		"description":                    rec.Description,
		"message":                        rec.Description,
		httpx.LegacyUpgradeFieldUpdate:   true,
		httpx.LegacyUpgradeFieldExternal: false,
		"status":                         rec.LegacyStatus,
		"executionStatus":                rec.ExecutionStatus,
		"stage":                          rec.LegacyStage,
		"stageNum":                       rec.StageNum,
		"stageStatus":                    rec.LegacyStatus,
		httpx.LegacyUpgradeFieldApps:     httpx.LegacyUpgradeAppValue,
		"userid":                         rec.UserID,
		"beginTime":                      rec.BeginTime,
		"endTime":                        endVal,
		"updateTime":                     rec.UpdateTime,
		"createdAt":                      rec.BeginTime,
		"schemaVersion":                  rec.SchemaVersion,
		"binarySha256":                   rec.BinaryDigest,
		"binaryDigest":                   rec.BinaryDigest,
		"canConfirm":                     rec.CanConfirm,
		"canClear":                       rec.CanClear,
	}
	if rec.EndTime.Valid {
		info["finishedAt"] = rec.EndTime.Time
	}
	return info
}

func (rec resolvedHistoryRecord) installDetailLogs() []map[string]any {
	return []map[string]any{
		{
			"projectId":  rec.ID,
			"id":         rec.Sort,
			"stage":      "end",
			"stageNum":   15,
			"status":     "success",
			"logText":    rec.InstallLogText,
			"userid":     "system",
			"createTime": rec.BeginTime,
			"updateTime": rec.BeginTime,
		},
	}
}

const canceledEvent = `EXISTS(SELECT 1 FROM upgrade_events e WHERE e.upgrade_id=u.id AND e.status='canceled')`

const unifiedHistoryUnionSQL = ` FROM (
 SELECT
  'installation' AS row_kind,
  i.id,
  i.seq AS sort,
  i.registered AS begin_time,
  i.registered AS end_time,
  i.registered AS update_time,
  i.schema_version,
  i.digest AS binary_digest,
  '' AS attempted_bundle,
  false AS canceled,
  i.build_version AS raw_build_version,
  '' AS raw_version,
  'success' AS raw_status,
  'end' AS raw_stage,
  '' AS raw_message,
  'system' AS userid,
  '' AS installation_id,
  '' AS install_build_version,
  '' AS install_digest,
  0 AS install_schema_version,
  (i.seq = (SELECT MIN(seq) FROM upgrade_platform_installs)) AS is_first,
  EXISTS(
   SELECT 1 FROM upgrade_platform_installs prev
   WHERE prev.seq < i.seq AND prev.digest = i.digest AND prev.schema_version = i.schema_version
  ) AS is_rollback,
  '' AS linked_version,
  COALESCE(
   (SELECT u2.version FROM upgrade_records u2
    WHERE u2.status = 'success' AND u2.binary_digest = i.digest AND u2.schema_version = i.schema_version
    ORDER BY u2.seq DESC LIMIT 1),
   ''
  ) AS matched_release_version,
  'success' AS legacy_status
 FROM upgrade_platform_installs i
 WHERE NOT i.hidden
  AND NOT EXISTS(SELECT 1 FROM upgrade_records u WHERE u.installation_id = i.id)
 UNION ALL
 SELECT
  'upgrade' AS row_kind,
  u.id,
  u.seq AS sort,
  u.created_at AS begin_time,
  u.finished_at AS end_time,
  u.updated_at AS update_time,
  u.schema_version,
  COALESCE(u.binary_digest, '') AS binary_digest,
  CASE WHEN u.run_started_at IS NOT NULL THEN u.bundle_digest ELSE '' END AS attempted_bundle,
  ` + canceledEvent + ` AS canceled,
  '' AS raw_build_version,
  u.version AS raw_version,
  u.status AS raw_status,
  u.stage AS raw_stage,
  COALESCE(u.message, '') AS raw_message,
  u.requested_by AS userid,
  COALESCE(u.installation_id, '') AS installation_id,
  COALESCE(inst.build_version, '') AS install_build_version,
  COALESCE(inst.digest, '') AS install_digest,
  COALESCE(inst.schema_version, 0) AS install_schema_version,
  false AS is_first,
  false AS is_rollback,
  '' AS linked_version,
  '' AS matched_release_version,
  CASE WHEN u.status IN ('waiting','queued') THEN 'running' ELSE u.status END AS legacy_status
 FROM upgrade_records u
 LEFT JOIN upgrade_platform_installs inst ON inst.id = u.installation_id
 WHERE ` + visibleUpgrade + `
) history WHERE ($1 = '' OR legacy_status = $1)`

func queryUnifiedHistory(ctx context.Context, tx *sql.Tx, statusFilter string, limit, offset int64, currentSchema int, runningVersion, runningDigest string) ([]resolvedHistoryRecord, error) {
	rows, err := tx.QueryContext(ctx, `SELECT
 row_kind, id, sort, begin_time, end_time, update_time, schema_version, binary_digest,
 raw_build_version, raw_version, raw_status, raw_stage, raw_message, userid,
 installation_id, install_build_version, install_digest, install_schema_version,
 is_first, is_rollback, linked_version, matched_release_version, attempted_bundle, canceled`+unifiedHistoryUnionSQL+`
 ORDER BY begin_time DESC, sort DESC, id LIMIT $2 OFFSET $3`, statusFilter, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []resolvedHistoryRecord{}
	for rows.Next() {
		var raw rawHistoryRow
		var bundle string
		if err := rows.Scan(
			&raw.RowKind, &raw.ID, &raw.Sort, &raw.BeginTime, &raw.EndTime, &raw.UpdateTime,
			&raw.SchemaVersion, &raw.BinaryDigest, &raw.RawBuildVersion, &raw.RawVersion,
			&raw.RawStatus, &raw.RawStage, &raw.RawMessage, &raw.UserID,
			&raw.InstallationID, &raw.InstallBuildVersion, &raw.InstallDigest, &raw.InstallSchemaVersion,
			&raw.IsFirst, &raw.IsRollback, &raw.LinkedVersion, &raw.MatchedReleaseVersion, &bundle, &raw.Canceled,
		); err != nil {
			return nil, err
		}
		rec := resolveHistoryRow(raw, currentSchema, runningVersion, runningDigest)
		if bundle != "" {
			rec.Attempt = Release{Version: raw.RawVersion, SchemaVersion: raw.SchemaVersion, BundleDigest: bundle, BinaryDigest: raw.BinaryDigest}
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func countUnifiedHistory(ctx context.Context, tx *sql.Tx, statusFilter string) (int64, error) {
	var total int64
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM (
 SELECT 'success' AS legacy_status
 FROM upgrade_platform_installs i
 WHERE NOT i.hidden
  AND NOT EXISTS(SELECT 1 FROM upgrade_records u WHERE u.installation_id = i.id)
 UNION ALL
 SELECT CASE WHEN u.status IN ('waiting','queued') THEN 'running' ELSE u.status END AS legacy_status
 FROM upgrade_records u
 WHERE `+visibleUpgrade+`
) history WHERE ($1 = '' OR legacy_status = $1)`, statusFilter).Scan(&total)
	return total, err
}

func loadLatestPlatformInstall(ctx context.Context, tx *sql.Tx, currentSchema int, runningVersion, runningDigest string) (resolvedHistoryRecord, bool, error) {
	var raw rawHistoryRow
	raw.RowKind = RecordKindInstallation
	err := tx.QueryRowContext(ctx, `SELECT
 i.id,
 i.seq,
 i.registered,
 i.schema_version,
 i.digest,
 i.build_version,
 (i.seq = (SELECT MIN(seq) FROM upgrade_platform_installs)) AS is_first,
 EXISTS(
  SELECT 1 FROM upgrade_platform_installs prev
  WHERE prev.seq < i.seq AND prev.digest = i.digest AND prev.schema_version = i.schema_version
 ) AS is_rollback,
 COALESCE(
  (SELECT u.version FROM upgrade_records u
   WHERE u.installation_id = i.id AND u.status = 'success'
   ORDER BY u.seq DESC LIMIT 1),
  ''
 ) AS linked_version,
 COALESCE(
  (SELECT u.version FROM upgrade_records u
   WHERE u.status = 'success' AND u.binary_digest = i.digest AND u.schema_version = i.schema_version
   ORDER BY u.seq DESC LIMIT 1),
  ''
 ) AS matched_release_version
FROM upgrade_platform_installs i
ORDER BY i.seq DESC LIMIT 1`).Scan(
		&raw.ID, &raw.Sort, &raw.BeginTime, &raw.SchemaVersion, &raw.BinaryDigest,
		&raw.RawBuildVersion, &raw.IsFirst, &raw.IsRollback, &raw.LinkedVersion, &raw.MatchedReleaseVersion,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return resolvedHistoryRecord{}, false, nil
	}
	if err != nil {
		return resolvedHistoryRecord{}, false, err
	}
	return resolveInstallRow(raw, currentSchema, runningVersion, runningDigest), true, nil
}

func loadVisibleInstallByID(ctx context.Context, tx *sql.Tx, id string, excludeLinked bool, currentSchema int, runningVersion, runningDigest string) (resolvedHistoryRecord, error) {
	var raw rawHistoryRow
	raw.RowKind = RecordKindInstallation
	extraWhere := ""
	if excludeLinked {
		extraWhere = " AND NOT EXISTS(SELECT 1 FROM upgrade_records u WHERE u.installation_id = i.id)"
	}
	err := tx.QueryRowContext(ctx, `SELECT
 i.id,
 i.seq,
 i.registered,
 i.schema_version,
 i.digest,
 i.build_version,
 (i.seq = (SELECT MIN(seq) FROM upgrade_platform_installs)) AS is_first,
 EXISTS(
  SELECT 1 FROM upgrade_platform_installs prev
  WHERE prev.seq < i.seq AND prev.digest = i.digest AND prev.schema_version = i.schema_version
 ) AS is_rollback,
 COALESCE(
  (SELECT u.version FROM upgrade_records u
   WHERE u.installation_id = i.id AND u.status = 'success'
   ORDER BY u.seq DESC LIMIT 1),
  ''
 ) AS linked_version,
 COALESCE(
  (SELECT u.version FROM upgrade_records u
   WHERE u.status = 'success' AND u.binary_digest = i.digest AND u.schema_version = i.schema_version
   ORDER BY u.seq DESC LIMIT 1),
  ''
 ) AS matched_release_version
FROM upgrade_platform_installs i
WHERE i.id = $1 AND NOT i.hidden`+extraWhere, id).Scan(
		&raw.ID, &raw.Sort, &raw.BeginTime, &raw.SchemaVersion, &raw.BinaryDigest,
		&raw.RawBuildVersion, &raw.IsFirst, &raw.IsRollback, &raw.LinkedVersion, &raw.MatchedReleaseVersion,
	)
	if err != nil {
		return resolvedHistoryRecord{}, err
	}
	return resolveInstallRow(raw, currentSchema, runningVersion, runningDigest), nil
}

func loadVisibleUpgradeByID(ctx context.Context, tx *sql.Tx, id string) (resolvedHistoryRecord, error) {
	var raw rawHistoryRow
	raw.RowKind = RecordKindUpgrade
	err := tx.QueryRowContext(ctx, `SELECT
 u.id,
 u.seq,
 u.created_at,
 u.finished_at,
 u.updated_at,
 u.schema_version,
 COALESCE(u.binary_digest, '') AS binary_digest,
 u.version,
 u.status,
 u.stage,
 COALESCE(u.message, '') AS message,
 u.requested_by,
 COALESCE(u.installation_id, '') AS installation_id,
 COALESCE(inst.build_version, '') AS install_build_version,
 COALESCE(inst.digest, '') AS install_digest,
 COALESCE(inst.schema_version, 0) AS install_schema_version,
 `+canceledEvent+` AS canceled
FROM upgrade_records u
LEFT JOIN upgrade_platform_installs inst ON inst.id = u.installation_id
WHERE u.id = $1 AND `+visibleUpgrade, id).Scan(
		&raw.ID, &raw.Sort, &raw.BeginTime, &raw.EndTime, &raw.UpdateTime,
		&raw.SchemaVersion, &raw.BinaryDigest, &raw.RawVersion, &raw.RawStatus,
		&raw.RawStage, &raw.RawMessage, &raw.UserID, &raw.InstallationID,
		&raw.InstallBuildVersion, &raw.InstallDigest, &raw.InstallSchemaVersion, &raw.Canceled,
	)
	if err != nil {
		return resolvedHistoryRecord{}, err
	}
	return resolveUpgradeRow(raw), nil
}

func loadUpgradeEventLogs(ctx context.Context, tx *sql.Tx, rec resolvedHistoryRecord) ([]map[string]any, error) {
	rows, err := tx.QueryContext(ctx, `SELECT
 upgrade_id, seq, stage, status, message, actor, created_at
FROM upgrade_events WHERE upgrade_id = $1 ORDER BY seq`, rec.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	logs := []map[string]any{}
	for rows.Next() {
		var projID, stage, status, msg, actor string
		var seq int64
		var createdAt time.Time
		if err := rows.Scan(&projID, &seq, &stage, &status, &msg, &actor, &createdAt); err != nil {
			return nil, err
		}
		visibleStage, stageNum := "end", 15
		switch stage {
		case "manualConfirm":
			visibleStage, stageNum = httpx.LegacyUpgradeStageCheck, 7
		case "install":
			visibleStage, stageNum = httpx.LegacyUpgradeStageStart, 8
		}
		visibleStatus := status
		if status == "waiting" || status == "queued" {
			visibleStatus = "running"
		}
		logText := msg
		if status == "success" && rec.VersionRecorded && (strings.TrimSpace(logText) == "" || logText == legacyUpgradeSuccessMsg) {
			logText = "升级到 " + rec.ProductVersion
		}
		ts := createdAt.UTC()
		logs = append(logs, map[string]any{
			"projectId":  projID,
			"id":         seq,
			"stage":      visibleStage,
			"stageNum":   stageNum,
			"status":     visibleStatus,
			"logText":    logText,
			"userid":     actor,
			"createTime": ts,
			"updateTime": ts,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return logs, nil
}

func currentSchemaVersionTx(ctx context.Context, tx *sql.Tx) (int, error) {
	var schemaVer int
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM store_schema_versions`).Scan(&schemaVer)
	return schemaVer, err
}

func hideUnlinkedInstallation(ctx context.Context, tx *sql.Tx, id string) (int64, error) {
	res, err := tx.ExecContext(ctx, `UPDATE upgrade_platform_installs
SET hidden = true
WHERE id = $1
  AND NOT hidden
  AND NOT EXISTS(SELECT 1 FROM upgrade_records u WHERE u.installation_id = upgrade_platform_installs.id)`, id)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
