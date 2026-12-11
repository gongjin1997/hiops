package workflow

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"hiops/internal/store"

	"github.com/xuri/excelize/v2"
)

// GetAcceptanceReport loads the immutable acceptance report for a project.
func (s *Service) GetAcceptanceReport(ctx context.Context, envID, projectID string) (AcceptanceReport, error) {
	var r AcceptanceReport
	var rawSnap []byte
	var signedAt sql.NullTime
	err := s.DB.QueryRowContext(ctx, `SELECT id, project_id, env_id, product, scenario, version_id, version,
 manifest_digest, plan_digest, report_digest, snapshot_json, executor, approver, accepted_by, accepted_at,
 signed_by, signed_at, signoff_note
FROM delivery_acceptance_reports WHERE env_id=$1 AND project_id=$2`, envID, projectID).Scan(
		&r.ID, &r.ProjectID, &r.EnvID, &r.Product, &r.Scenario, &r.VersionID, &r.Version,
		&r.ManifestDigest, &r.PlanDigest, &r.ReportDigest, &rawSnap,
		&r.Executor, &r.Approver, &r.AcceptedBy, &r.AcceptedAt,
		&r.SignedBy, &signedAt, &r.SignoffNote,
	)
	if err != nil {
		return AcceptanceReport{}, err
	}
	if signedAt.Valid {
		t := signedAt.Time
		r.SignedAt = &t
	}
	if len(rawSnap) > 0 {
		_ = json.Unmarshal(rawSnap, &r.Snapshot)
	}
	return r, nil
}

// RecordReportSignoff records customer sign-off metadata on an immutable acceptance report
// without mutating snapshot_json (enforced by PostgreSQL trigger).
func (s *Service) RecordReportSignoff(ctx context.Context, envID, projectID string, req SignoffRequest, actorID, actorName, actorType string) (AcceptanceReport, error) {
	signedBy := strings.TrimSpace(req.SignedBy)
	if signedBy == "" {
		return AcceptanceReport{}, errors.New("客户签收人（signedBy）不能为空")
	}
	res, err := s.DB.ExecContext(ctx, `UPDATE delivery_acceptance_reports
 SET signed_by=$3, signed_at=now(), signoff_note=$4
 WHERE env_id=$1 AND project_id=$2 AND signed_by=''`,
		envID, projectID, signedBy, strings.TrimSpace(req.SignoffNote),
	)
	if err != nil {
		return AcceptanceReport{}, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return AcceptanceReport{}, errors.New("验收报告不存在或已完成客户签收")
	}
	s.recordEnvAudit(ctx, envID, actorID, actorName, actorType, "delivery.report.signoff", projectID, map[string]any{
		"signedBy": signedBy,
	})
	return s.GetAcceptanceReport(ctx, envID, projectID)
}

// RenderReportXLSX builds an Excel (.xlsx) workbook from an immutable AcceptanceReport.
func RenderReportXLSX(r AcceptanceReport) ([]byte, error) {
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()

	// Sheet 1: 交付总览
	s1 := "交付总览"
	_ = f.SetSheetName("Sheet1", s1)
	overviewRows := [][]any{
		{"字段", "值"},
		{"报告编号", r.ID},
		{"工程名称", r.Snapshot.ProjectName},
		{"环境", r.EnvID},
		{"产品", r.Product},
		{"交付场景", r.Snapshot.ScenarioLabel},
		{"交付版本", r.Version},
		{"清单摘要(SHA-256)", r.ManifestDigest},
		{"计划摘要(SHA-256)", r.PlanDigest},
		{"报告快照摘要(SHA-256)", r.ReportDigest},
		{"执行人", r.Executor},
		{"审批人", r.Approver},
		{"验收人", r.AcceptedBy},
		{"验收时间", r.AcceptedAt.UTC().Format(time.RFC3339)},
		{"客户签收人", r.SignedBy},
		{"签收备注", r.SignoffNote},
	}
	for i, row := range overviewRows {
		cell, _ := excelize.CoordinatesToCellName(1, i+1)
		_ = f.SetSheetRow(s1, cell, &row)
	}

	// Sheet 2: 服务明细
	s2 := "服务部署与检查明细"
	_, _ = f.NewSheet(s2)
	header2 := []any{"序号", "服务名", "目标", "类型", "动作", "原版本", "目标版本", "执行状态", "检查状态", "耗时(ms)", "豁免", "豁免理由"}
	_ = f.SetSheetRow(s2, "A1", &header2)
	for i, it := range r.Snapshot.Items {
		row := []any{it.Seq, it.ServiceName, it.TargetKey, it.TargetKind, it.Action, it.FromVersion, it.ToVersion, it.ExecutionStatus, it.CheckStatus, it.DurationMS, it.Waived, it.WaiveReason}
		cell, _ := excelize.CoordinatesToCellName(1, i+2)
		_ = f.SetSheetRow(s2, cell, &row)
	}

	// Sheet 3: 参数与制品快照
	s3 := "参数与制品快照"
	_, _ = f.NewSheet(s3)
	header3 := []any{"类别", "作用域/服务", "名称/键", "值/版本", "密文/摘要"}
	_ = f.SetSheetRow(s3, "A1", &header3)
	rowIdx := 2
	for _, p := range r.Snapshot.RedactedParams {
		scope := p.Scope
		if p.ServiceName != "" {
			scope += ":" + p.ServiceName
		}
		row := []any{"参数", scope, p.Key, p.Value, fmt.Sprintf("sensitive=%v", p.Sensitive)}
		cell, _ := excelize.CoordinatesToCellName(1, rowIdx)
		_ = f.SetSheetRow(s3, cell, &row)
		rowIdx++
	}
	for _, a := range r.Snapshot.Artifacts {
		row := []any{"制品", a.ServiceName, a.Name, a.Version, a.SHA256}
		cell, _ := excelize.CoordinatesToCellName(1, rowIdx)
		_ = f.SetSheetRow(s3, cell, &row)
		rowIdx++
	}

	var buf bytes.Buffer
	if err := f.Write(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// RenderReportPDF builds a standards-compliant, self-contained PDF 1.4 summary document
// from an immutable AcceptanceReport without external binary dependencies.
func RenderReportPDF(r AcceptanceReport) []byte {
	lines := []string{
		"Hand Infra OPS - Delivery Acceptance Report",
		"============================================================",
		fmt.Sprintf("Report ID      : %s", r.ID),
		fmt.Sprintf("Project ID     : %s (%s)", r.ProjectID, asciiSafe(r.Snapshot.ProjectName)),
		fmt.Sprintf("Environment    : %s", r.EnvID),
		fmt.Sprintf("Product/Version: %s @ %s (%s)", r.Product, r.Version, r.Scenario),
		fmt.Sprintf("Manifest SHA256: %s", r.ManifestDigest),
		fmt.Sprintf("Plan SHA256    : %s", r.PlanDigest),
		fmt.Sprintf("Report SHA256  : %s", r.ReportDigest),
		fmt.Sprintf("Executor       : %s  |  Approver: %s", r.Executor, r.Approver),
		fmt.Sprintf("Accepted By    : %s  at  %s", r.AcceptedBy, r.AcceptedAt.UTC().Format(time.RFC3339)),
	}
	if r.SignedBy != "" {
		lines = append(lines, fmt.Sprintf("Customer Signoff: %s", asciiSafe(r.SignedBy)))
	}
	lines = append(lines, "------------------------------------------------------------", "Service Delivery & Check Results:")
	for _, it := range r.Snapshot.Items {
		lines = append(lines, fmt.Sprintf("  [%02d] %-16s %-18s action=%-9s exec=%-10s check=%-10s (%s->%s)",
			it.Seq, it.ServiceName, it.TargetKey, it.Action, it.ExecutionStatus, it.CheckStatus, it.FromVersion, it.ToVersion))
	}
	if len(r.Snapshot.Waivers) > 0 {
		lines = append(lines, "------------------------------------------------------------", fmt.Sprintf("Waivers Recorded: %d", len(r.Snapshot.Waivers)))
	}
	lines = append(lines, fmt.Sprintf("Parameters Snapshot: %d entries (secrets redacted) | Artifacts: %d",
		len(r.Snapshot.RedactedParams), len(r.Snapshot.Artifacts)))

	var content bytes.Buffer
	content.WriteString("BT\n/F1 10 Tf\n40 770 Td\n14 TL\n")
	for idx, ln := range lines {
		if idx >= 50 {
			break
		}
		esc := pdfEscape(ln)
		if idx == 0 {
			content.WriteString("(" + esc + ") Tj\n")
		} else {
			content.WriteString("T* (" + esc + ") Tj\n")
		}
	}
	content.WriteString("ET\n")
	stream := content.Bytes()

	objs := []string{
		"1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n",
		"2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 >>\nendobj\n",
		"3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 4 0 R >> >> /Contents 5 0 R >>\nendobj\n",
		"4 0 obj\n<< /Type /Font /Subtype /Type1 /BaseFont /Courier >>\nendobj\n",
		fmt.Sprintf("5 0 obj\n<< /Length %d >>\nstream\n%sendstream\nendobj\n", len(stream), string(stream)),
	}

	var out bytes.Buffer
	out.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objs)+1)
	for i, o := range objs {
		offsets[i+1] = out.Len()
		out.WriteString(o)
	}
	xrefOffset := out.Len()
	out.WriteString(fmt.Sprintf("xref\n0 %d\n0000000000 65535 f \n", len(objs)+1))
	for i := 1; i <= len(objs); i++ {
		out.WriteString(fmt.Sprintf("%010d 00000 n \n", offsets[i]))
	}
	out.WriteString(fmt.Sprintf("trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xrefOffset))
	return out.Bytes()
}

func pdfEscape(s string) string {
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, "(", "\\(")
	s = strings.ReplaceAll(s, ")", "\\)")
	return s
}

func asciiSafe(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= 32 && r <= 126 {
			b.WriteRune(r)
		} else {
			b.WriteByte('?')
		}
	}
	return b.String()
}

// ListDeliveryLedger returns delivery history across local accepted projects AND imported
// cross-site D2 delivery return packages, filterable by envID, product, version, scenario.
func (s *Service) ListDeliveryLedger(ctx context.Context, envID, product, ver, scenario string, limit int) ([]LedgerEntry, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT r.id, 'local', r.env_id, r.project_id, coalesce(p.name,''),
 r.product, r.version, r.scenario, coalesce(p.status,'accepted'), r.plan_digest, r.report_digest,
 r.accepted_by, r.accepted_at, r.signed_by, r.signed_at, false
FROM delivery_acceptance_reports r
LEFT JOIN delivery_v2_projects p ON p.id=r.project_id
WHERE ($1='' OR r.env_id=$1) AND ($2='' OR r.product=$2) AND ($3='' OR r.version=$3) AND ($4='' OR r.scenario=$4)
UNION ALL
SELECT rp.id, rp.source_site, rp.env_id, rp.project_id, coalesce(rp.payload_json->>'projectName',''),
 rp.product, rp.version, rp.scenario, 'accepted', coalesce(rp.payload_json->'report'->>'planDigest',''),
 rp.package_digest, coalesce(rp.payload_json->'report'->>'acceptedBy',''), rp.created_at,
 coalesce(rp.payload_json->'report'->>'signedBy',''), NULL, true
FROM delivery_return_packages rp
WHERE rp.direction='imported' AND ($1='' OR rp.env_id=$1) AND ($2='' OR rp.product=$2) AND ($3='' OR rp.version=$3) AND ($4='' OR rp.scenario=$4)
ORDER BY 13 DESC NULLS LAST, 1 DESC
LIMIT $5`, strings.TrimSpace(envID), strings.TrimSpace(product), strings.TrimSpace(ver), strings.TrimSpace(scenario), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]LedgerEntry, 0)
	for rows.Next() {
		var e LedgerEntry
		var accAt, sigAt sql.NullTime
		if err := rows.Scan(&e.ID, &e.SourceSite, &e.EnvID, &e.ProjectID, &e.ProjectName,
			&e.Product, &e.Version, &e.Scenario, &e.Status, &e.PlanDigest, &e.ReportDigest,
			&e.AcceptedBy, &accAt, &e.SignedBy, &sigAt, &e.ImportedFromReturn); err != nil {
			return nil, err
		}
		if accAt.Valid {
			t := accAt.Time
			e.AcceptedAt = &t
		}
		if sigAt.Valid {
			t := sigAt.Time
			e.SignedAt = &t
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// ComputeReturnPackageDigest computes the tamper-evident SHA-256 digest of a ReturnPackage.
func ComputeReturnPackageDigest(pkg ReturnPackage) (string, error) {
	pkg.PackageDigest = ""
	raw, err := json.Marshal(pkg)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// ExportReturnPackage exports an accepted project's immutable report as a D2 Delivery Return Package.
func (s *Service) ExportReturnPackage(ctx context.Context, envID, projectID, sourceSite, actorID, actorName, actorType string) (ReturnPackage, error) {
	report, err := s.GetAcceptanceReport(ctx, envID, projectID)
	if err != nil {
		return ReturnPackage{}, fmt.Errorf("未找到已验收项目的验收报告，无法导出回传包: %w", err)
	}
	if strings.TrimSpace(sourceSite) == "" {
		sourceSite = "site-" + envID
	}
	pkg := ReturnPackage{
		FormatVersion: 1,
		PackageID:     store.UID(),
		SourceSite:    strings.TrimSpace(sourceSite),
		ExportedAt:    time.Now().UTC(),
		ExportedBy:    actorID,
		EnvID:         envID,
		ProjectID:     projectID,
		ProjectName:   report.Snapshot.ProjectName,
		Product:       report.Product,
		Version:       report.Version,
		Scenario:      report.Scenario,
		Report:        report,
	}
	digest, err := ComputeReturnPackageDigest(pkg)
	if err != nil {
		return ReturnPackage{}, err
	}
	pkg.PackageDigest = digest
	raw, err := json.Marshal(pkg)
	if err != nil {
		return ReturnPackage{}, err
	}
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO delivery_return_packages(
 id, source_site, env_id, project_id, product, version, scenario, package_digest, payload_json, direction, actor_id
) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,'exported',$10)`,
		pkg.PackageID, pkg.SourceSite, envID, projectID, pkg.Product, pkg.Version, pkg.Scenario, pkg.PackageDigest, raw, actorID,
	); err != nil {
		return ReturnPackage{}, err
	}
	s.recordEnvAudit(ctx, envID, actorID, actorName, actorType, "delivery.return_package.export", pkg.PackageID, map[string]any{
		"projectId":     projectID,
		"sourceSite":    pkg.SourceSite,
		"packageDigest": pkg.PackageDigest,
	})
	return pkg, nil
}

// ImportReturnPackage verifies SHA-256 integrity of a D2 Delivery Return Package from another site
// and imports it into the platform delivery ledger (rejects tampered packages!).
func (s *Service) ImportReturnPackage(ctx context.Context, pkg ReturnPackage, actorID, actorName, actorType string) (ReturnPackageRecord, error) {
	if pkg.FormatVersion != 1 || strings.TrimSpace(pkg.SourceSite) == "" || strings.TrimSpace(pkg.Product) == "" || strings.TrimSpace(pkg.PackageDigest) == "" {
		return ReturnPackageRecord{}, errors.New("回传包格式无效或缺少必填摘要字段")
	}
	expected, err := ComputeReturnPackageDigest(pkg)
	if err != nil {
		return ReturnPackageRecord{}, err
	}
	if !strings.EqualFold(expected, strings.TrimSpace(pkg.PackageDigest)) {
		return ReturnPackageRecord{}, errors.New("交付回传包 SHA-256 摘要校验失败（内容已被篡改）")
	}
	// Also verify inner report snapshot digest matches report.ReportDigest!
	snapBytes, err := json.Marshal(pkg.Report.Snapshot)
	if err != nil {
		return ReturnPackageRecord{}, err
	}
	snapSum := sha256.Sum256(snapBytes)
	if pkg.Report.ReportDigest != "" && !strings.EqualFold(hex.EncodeToString(snapSum[:]), pkg.Report.ReportDigest) {
		return ReturnPackageRecord{}, errors.New("回传包内验收报告快照摘要不一致")
	}
	recID := store.UID()
	raw, _ := json.Marshal(pkg)
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO delivery_return_packages(
 id, source_site, env_id, project_id, product, version, scenario, package_digest, payload_json, direction, actor_id
) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,'imported',$10)`,
		recID, pkg.SourceSite, pkg.EnvID, pkg.ProjectID, pkg.Product, pkg.Version, pkg.Scenario, pkg.PackageDigest, raw, actorID,
	); err != nil {
		return ReturnPackageRecord{}, err
	}
	s.recordPlatformAudit(ctx, actorID, actorName, actorType, "delivery.return_package.import", recID, map[string]any{
		"sourceSite":    pkg.SourceSite,
		"product":       pkg.Product,
		"version":       pkg.Version,
		"packageDigest": pkg.PackageDigest,
	})
	return ReturnPackageRecord{
		ID:            recID,
		SourceSite:    pkg.SourceSite,
		EnvID:         pkg.EnvID,
		ProjectID:     pkg.ProjectID,
		Product:       pkg.Product,
		Version:       pkg.Version,
		Scenario:      pkg.Scenario,
		PackageDigest: pkg.PackageDigest,
		Direction:     "imported",
		ActorID:       actorID,
		CreatedAt:     time.Now().UTC(),
	}, nil
}

// ListReturnPackages lists exported and imported D2 Delivery Return Packages.
func (s *Service) ListReturnPackages(ctx context.Context, direction string, limit int) ([]ReturnPackageRecord, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT id, source_site, env_id, project_id, product, version, scenario, package_digest, direction, actor_id, created_at
FROM delivery_return_packages
WHERE ($1='' OR direction=$1)
ORDER BY created_at DESC, id DESC LIMIT $2`, strings.TrimSpace(direction), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ReturnPackageRecord, 0)
	for rows.Next() {
		var r ReturnPackageRecord
		if err := rows.Scan(&r.ID, &r.SourceSite, &r.EnvID, &r.ProjectID, &r.Product, &r.Version, &r.Scenario, &r.PackageDigest, &r.Direction, &r.ActorID, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
