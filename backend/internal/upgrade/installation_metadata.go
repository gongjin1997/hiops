package upgrade

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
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
)

var (
	productVersionPattern = regexp.MustCompile(`^v?(0|[1-9][0-9]{0,4})(\.(0|[1-9][0-9]{0,4})){1,3}(-[A-Za-z0-9.-]{1,32})?$`)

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
	RowKind               string
	ID                    string
	Sort                  int64
	BeginTime             time.Time
	EndTime               sql.NullTime
	UpdateTime            time.Time
	SchemaVersion         int
	BinaryDigest          string
	RawVersion            string
	RawStatus             string
	RawStage              string
	RawMessage            string
	UserID                string
	IsCurrent             bool
	IsFirst               bool
	IsRollback            bool
	LinkedVersion         string
	MatchedReleaseVersion string
}

// The candidate is read after the database snapshot. Only list rows can
// report whether that exact candidate can be retried.
type PlatformUpgradeStatus struct {
	SchemaVersion          int                          `json:"schemaVersion"`
	CurrentVersion         string                       `json:"currentVersion"`
	CurrentVersionRecorded bool                         `json:"currentVersionRecorded"`
	CurrentVersionSource   string                       `json:"currentVersionSource" enum:"release,installation,runtime,unrecorded"`
	CurrentBuild           string                       `json:"currentBuild"`
	CurrentDigest          string                       `json:"currentDigest"`
	CandidateAvailable     bool                         `json:"candidateAvailable"`
	CandidateVersion       string                       `json:"candidateVersion"`
	CandidateMessage       string                       `json:"candidateMessage"`
	CandidateSchemaVersion int                          `json:"candidateSchemaVersion,omitempty"`
	CandidateBinaryDigest  string                       `json:"candidateBinaryDigest,omitempty"`
	CandidateBundleDigest  string                       `json:"candidateBundleDigest,omitempty"`
	CandidateETag          string                       `json:"candidateETag,omitempty"`
	History                []PlatformUpgradeHistoryItem `json:"history" present:"true"`
}

type PlatformUpgradeHistoryItem struct {
	ID              string     `json:"id"`
	RecordKind      string     `json:"recordKind" enum:"installation,upgrade"`
	EventType       string     `json:"eventType" enum:"first_install,upgrade,rollback,install"`
	Version         string     `json:"version"`
	ProductVersion  string     `json:"productVersion"`
	VersionRecorded bool       `json:"versionRecorded"`
	VersionSource   string     `json:"versionSource" enum:"release,installation,runtime,unrecorded"`
	BuildVersion    string     `json:"buildVersion"`
	Status          string     `json:"status"`
	Stage           string     `json:"stage"`
	SchemaVersion   int        `json:"schemaVersion"`
	BinaryDigest    string     `json:"binaryDigest"`
	Message         string     `json:"message"`
	RequestedBy     string     `json:"requestedBy"`
	CreatedAt       time.Time  `json:"createdAt"`
	UpdatedAt       time.Time  `json:"updatedAt"`
	FinishedAt      *time.Time `json:"finishedAt,omitempty"`
	CanConfirm      bool       `json:"canConfirm"`
	CanCancel       bool       `json:"canCancel"`
	CanRetry        *bool      `json:"canRetry,omitempty"`
	CanClear        bool       `json:"canClear"`
}

type PlatformUpgradeEvent struct {
	ID        int64     `json:"id"`
	Stage     string    `json:"stage"`
	Status    string    `json:"status"`
	Message   string    `json:"message"`
	Actor     string    `json:"actor"`
	CreatedAt time.Time `json:"createdAt"`
}

type PlatformUpgradeDetail struct {
	Info PlatformUpgradeHistoryItem `json:"info"`
	Logs []PlatformUpgradeEvent     `json:"logs" present:"true"`
}

type resolvedHistoryRecord struct {
	PlatformUpgradeHistoryItem
	Attempt        Release
	Sort           int64
	InstallLogText string
}

func (s *Service) resolveInstallRow(raw rawHistoryRow) resolvedHistoryRecord {
	buildVer := FormatBuildIdentifier(raw.SchemaVersion, raw.BinaryDigest)
	productVer := ""
	versionSource := VersionSourceUnrecorded
	if v := NormalizeProductVersion(raw.LinkedVersion); v != "" {
		productVer = v
		versionSource = VersionSourceRelease
	} else if raw.RawVersion != "" {
		productVer = raw.RawVersion
		versionSource = VersionSourceInstallation
	} else if v := NormalizeProductVersion(raw.MatchedReleaseVersion); v != "" {
		productVer = v
		versionSource = VersionSourceRelease
	} else if raw.IsCurrent && raw.BinaryDigest == s.evidencedRunningDigest() {
		if productVer = s.evidencedRunningVersion(); productVer != "" {
			versionSource = VersionSourceRuntime
		}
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

	at := raw.BeginTime.UTC()
	return resolvedHistoryRecord{
		Sort:           raw.Sort,
		InstallLogText: logText,
		PlatformUpgradeHistoryItem: PlatformUpgradeHistoryItem{
			ID: raw.ID, RecordKind: RecordKindInstallation, EventType: eventType,
			Version: displayVer, ProductVersion: productVer, VersionRecorded: recorded, VersionSource: versionSource,
			BuildVersion: buildVer, BinaryDigest: raw.BinaryDigest, SchemaVersion: raw.SchemaVersion,
			Status: "success", Stage: "end", Message: desc, RequestedBy: "system",
			CreatedAt: at, FinishedAt: &at, UpdatedAt: at, CanClear: true,
		},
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
	if raw.RawStatus == "success" {
		buildVer = FormatBuildIdentifier(raw.SchemaVersion, raw.BinaryDigest)
	}

	confirm := raw.RawStage == "manualConfirm" && raw.RawStatus == "waiting"
	var finish *time.Time
	if raw.EndTime.Valid {
		at := raw.EndTime.Time.UTC()
		finish = &at
	}
	return resolvedHistoryRecord{
		Sort: raw.Sort,
		PlatformUpgradeHistoryItem: PlatformUpgradeHistoryItem{
			ID: raw.ID, RecordKind: RecordKindUpgrade, EventType: EventTypeUpgrade,
			Version: displayVer, ProductVersion: productVer, VersionRecorded: recorded, VersionSource: versionSource,
			BuildVersion: buildVer, BinaryDigest: raw.BinaryDigest, SchemaVersion: raw.SchemaVersion,
			Status: raw.RawStatus, Stage: raw.RawStage, Message: upgradeMessage(raw.RawStatus, productVer, raw.RawMessage),
			RequestedBy: raw.UserID, CreatedAt: raw.BeginTime.UTC(), UpdatedAt: raw.UpdateTime.UTC(), FinishedAt: finish,
			CanConfirm: confirm, CanCancel: confirm, CanClear: raw.RawStatus == "success" || raw.RawStatus == "fail" || raw.RawStatus == "canceled",
		},
	}
}

func upgradeMessage(status, version, message string) string {
	if status == "success" && version != "" && strings.TrimSpace(message) == "" {
		return "升级到 " + version
	}
	return message
}

func (rec resolvedHistoryRecord) installationDetail() PlatformUpgradeDetail {
	return PlatformUpgradeDetail{
		Info: rec.PlatformUpgradeHistoryItem,
		Logs: []PlatformUpgradeEvent{{
			ID: rec.Sort, Stage: rec.Stage, Status: rec.Status, Message: rec.InstallLogText,
			Actor: rec.RequestedBy, CreatedAt: rec.CreatedAt,
		}},
	}
}

// Current, list and detail read the same evidence. An earlier successful
// installation can identify a rollback, never the other way around.
const installHistory = `SELECT 'installation' AS kind, i.id, i.seq, i.registered AS started,
 i.registered AS finished,i.registered AS updated,i.schema_version,i.digest,i.product_version,
 'success' AS status,'end' AS stage,'' AS message,'system' AS actor,
 i.seq=(SELECT min(seq) FROM upgrade_platform_installs) AS first_install,
 EXISTS(SELECT 1 FROM upgrade_platform_installs p WHERE p.seq<i.seq
        AND p.digest=i.digest AND p.schema_version=i.schema_version) AS rollback,
 i.seq=(SELECT max(seq) FROM upgrade_platform_installs)
    AND i.schema_version=(SELECT version FROM schema_version) AS current_install,
 coalesce(link.version,'') AS linked_version,
 CASE WHEN i.product_version='' AND link.id IS NULL THEN coalesce((
    SELECT u.version FROM upgrade_platform_installs p JOIN upgrade_records u ON u.installation_id=p.id
    WHERE p.digest=i.digest AND p.schema_version=i.schema_version AND p.seq<i.seq
    ORDER BY p.seq DESC LIMIT 1),'') ELSE '' END AS matched_version,
 '' AS attempted_bundle
 FROM upgrade_platform_installs i LEFT JOIN upgrade_records link ON link.installation_id=i.id`

const visibleHistory = `SELECT * FROM (` + installHistory + `
 WHERE NOT i.hidden AND link.id IS NULL
 UNION ALL
 SELECT 'upgrade',u.id,u.seq,u.created_at,u.finished_at,u.updated_at,u.schema_version,u.binary_digest,
 u.version,u.status,u.stage,u.message,u.requested_by,false,false,false,'','',
 CASE WHEN u.run_started_at IS NOT NULL THEN u.bundle_digest ELSE '' END
 FROM upgrade_records u WHERE ` + visibleUpgrade + `) h`

func (s *Service) scanHistory(row interface{ Scan(...any) error }) (resolvedHistoryRecord, error) {
	var raw rawHistoryRow
	var bundle string
	if err := row.Scan(&raw.RowKind, &raw.ID, &raw.Sort, &raw.BeginTime, &raw.EndTime, &raw.UpdateTime,
		&raw.SchemaVersion, &raw.BinaryDigest, &raw.RawVersion, &raw.RawStatus, &raw.RawStage, &raw.RawMessage, &raw.UserID,
		&raw.IsFirst, &raw.IsRollback, &raw.IsCurrent, &raw.LinkedVersion, &raw.MatchedReleaseVersion, &bundle); err != nil {
		return resolvedHistoryRecord{}, err
	}
	if raw.RowKind == RecordKindInstallation {
		return s.resolveInstallRow(raw), nil
	}
	rec := resolveUpgradeRow(raw)
	if bundle != "" {
		rec.Attempt = Release{Version: raw.RawVersion, SchemaVersion: raw.SchemaVersion, BundleDigest: bundle, BinaryDigest: raw.BinaryDigest}
	}
	return rec, nil
}

func (s *Service) queryUnifiedHistory(ctx context.Context, tx *sql.Tx) ([]resolvedHistoryRecord, error) {
	rows, err := tx.QueryContext(ctx, visibleHistory+` ORDER BY started DESC,seq DESC,id LIMIT 100`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []resolvedHistoryRecord
	for rows.Next() {
		rec, err := s.scanHistory(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func loadUpgradeEventLogs(ctx context.Context, tx *sql.Tx, rec resolvedHistoryRecord) ([]PlatformUpgradeEvent, error) {
	rows, err := tx.QueryContext(ctx, `SELECT seq,stage,status,message,actor,created_at
 FROM upgrade_events WHERE upgrade_id=$1 ORDER BY seq`, rec.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	logs := []PlatformUpgradeEvent{}
	for rows.Next() {
		var event PlatformUpgradeEvent
		if err := rows.Scan(&event.ID, &event.Stage, &event.Status, &event.Message, &event.Actor, &event.CreatedAt); err != nil {
			return nil, err
		}
		event.Message = upgradeMessage(event.Status, rec.ProductVersion, event.Message)
		event.CreatedAt = event.CreatedAt.UTC()
		logs = append(logs, event)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return logs, nil
}

func currentSchemaVersionTx(ctx context.Context, tx *sql.Tx) (int, error) {
	var schemaVer int
	err := tx.QueryRowContext(ctx, `SELECT version FROM schema_version`).Scan(&schemaVer)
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
