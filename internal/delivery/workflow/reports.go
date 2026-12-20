package workflow

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"hiops/internal/httpx"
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

var errReportNotSignable = errors.New("验收报告不存在或已完成客户签收")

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
		return AcceptanceReport{}, errReportNotSignable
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
	header2 := []any{"序号", "服务名", "目标", "类型", "动作", "原版本", "目标版本", "执行状态", "检查状态", "耗时(ms)", "豁免", "豁免理由", "模板版本", "制品摘要", "执行编号", "渲染摘要"}
	_ = f.SetSheetRow(s2, "A1", &header2)
	for i, it := range r.Snapshot.Items {
		row := []any{it.Seq, it.ServiceName, it.TargetKey, it.TargetKind, it.Action, it.FromVersion, it.ToVersion, it.ExecutionStatus, it.CheckStatus, it.DurationMS, it.Waived, it.WaiveReason, it.TemplateVersion, it.ArtifactDigest, it.ExecutionID, it.RenderDigest}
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
	if len(r.Snapshot.RollbackVersions) > 0 {
		const sheet = "实际回滚版本"
		_, _ = f.NewSheet(sheet)
		header := []any{"目标版本", "版本编号", "清单摘要", "成功计划项编号", "服务名", "制品编号", "制品名称", "制品摘要"}
		_ = f.SetSheetRow(sheet, "A1", &header)
		row := 2
		for _, v := range r.Snapshot.RollbackVersions {
			values := []any{v.Version, v.VersionID, v.ManifestDigest}
			for _, id := range v.PlanItemIDs {
				entry := append(slices.Clone(values), id)
				_ = f.SetSheetRow(sheet, fmt.Sprintf("A%d", row), &entry)
				row++
			}
			for _, a := range v.Artifacts {
				entry := append(slices.Clone(values), "", a.ServiceName, a.ArtifactID, a.Name, a.SHA256)
				_ = f.SetSheetRow(sheet, fmt.Sprintf("A%d", row), &entry)
				row++
			}
		}
		_ = f.SetColWidth(sheet, "A", "H", 32)
		_ = f.SetColWidth(sheet, "C", "C", 70)
		_ = f.SetColWidth(sheet, "H", "H", 70)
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
		lines = append(lines, fmt.Sprintf("  [%02d] %s @ %s", it.Seq, it.ServiceName, it.TargetKey),
			fmt.Sprintf("       action=%s exec=%s check=%s (%s->%s)", it.Action, it.ExecutionStatus, it.CheckStatus, it.FromVersion, it.ToVersion))
		for _, field := range []struct{ name, value string }{
			{"tpl", it.TemplateVersion}, {"run", it.ExecutionID},
			{"artifact", it.ArtifactDigest}, {"render", it.RenderDigest},
		} {
			if field.value != "" {
				lines = append(lines, "       "+field.name+"="+field.value)
			}
		}
	}
	if len(r.Snapshot.Waivers) > 0 {
		lines = append(lines, "------------------------------------------------------------", fmt.Sprintf("Waivers Recorded: %d", len(r.Snapshot.Waivers)))
	}
	lines = append(lines, fmt.Sprintf("Parameters Snapshot: %d entries (secrets redacted) | Artifacts: %d",
		len(r.Snapshot.RedactedParams), len(r.Snapshot.Artifacts)))
	for _, v := range r.Snapshot.RollbackVersions {
		lines = append(lines, "Rollback to "+v.Version+" ("+v.VersionID+")", "Manifest SHA256: "+v.ManifestDigest)
		for _, id := range v.PlanItemIDs {
			lines = append(lines, "  Plan item "+id)
		}
		for _, a := range v.Artifacts {
			lines = append(lines, "  "+a.ServiceName+" / "+a.ArtifactID+" / "+a.Name, "  SHA256: "+a.SHA256)
		}
	}
	// Preserve the complete evidence even when the instance list fills a page.
	objs := []string{
		"1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n",
		"",
		"3 0 obj\n<< /Type /Font /Subtype /Type1 /BaseFont /Courier >>\nendobj\n",
	}
	var pages []string
	// Courier at 8pt fits 112 characters between 36pt margins on a 612pt page.
	// Wrap the printable text before PDF escaping and before counting pages.
	var printable []string
	for _, line := range lines {
		line = asciiSafe(line)
		for len(line) > 112 {
			printable = append(printable, line[:112])
			line = line[112:]
		}
		printable = append(printable, line)
	}
	for page := range slices.Chunk(printable, 50) {
		var content strings.Builder
		content.WriteString("BT\n/F1 8 Tf\n36 760 Td\n14 TL\n")
		for _, ln := range page {
			fmt.Fprintf(&content, "(%s) Tj T*\n", pdfEscape(ln))
		}
		content.WriteString("ET\n")
		id := len(objs) + 1
		pages = append(pages, fmt.Sprintf("%d 0 R", id))
		objs = append(objs,
			fmt.Sprintf("%d 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 3 0 R >> >> /Contents %d 0 R >>\nendobj\n", id, id+1),
			fmt.Sprintf("%d 0 obj\n<< /Length %d >>\nstream\n%sendstream\nendobj\n", id+1, content.Len(), content.String()))
	}
	objs[1] = fmt.Sprintf("2 0 obj\n<< /Type /Pages /Kids [%s] /Count %d >>\nendobj\n", strings.Join(pages, " "), len(pages))

	var out bytes.Buffer
	out.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objs)+1)
	for i, o := range objs {
		offsets[i+1] = out.Len()
		out.WriteString(o)
	}
	xrefOffset := out.Len()
	fmt.Fprintf(&out, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for i := 1; i <= len(objs); i++ {
		fmt.Fprintf(&out, "%010d 00000 n \n", offsets[i])
	}
	fmt.Fprintf(&out, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xrefOffset)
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

// DeliveryLedgerPage uses an exclusive boundary: the last item actually
// returned, never the extra row read to establish that another page exists.
type DeliveryLedgerPage struct {
	Items      []LedgerEntry `json:"items" required:"true"`
	NextCursor string        `json:"nextCursor,omitempty"`
}

type ledgerFilter struct {
	env, product, version, scenario, search string
	route, subject, actor                   string
}

type ledgerCursor struct {
	ID    string     `json:"id"`
	At    *time.Time `json:"at"`
	Scope string     `json:"scope"`
}

// The binding prevents accidental reuse across users, routes or filters.
// It confers no authority. Every page goes through the original route checks.
func (q ledgerFilter) cursor(id string, at *time.Time) string {
	if at != nil {
		utc := at.UTC()
		at = &utc
	}
	raw, _ := json.Marshal([]any{q.route, q.subject, q.actor, q.env, q.product, q.version, q.scenario, q.search, id, at})
	return httpx.EncodeCursor(ledgerCursor{ID: id, At: at, Scope: store.TokenDigest(string(raw))})
}

// ListDeliveryLedger retains the first-page contract for existing Go callers.
func (s *Service) ListDeliveryLedger(ctx context.Context, envID, product, ver, scenario string, limit int) ([]LedgerEntry, error) {
	q := ledgerFilter{env: strings.TrimSpace(envID), product: strings.TrimSpace(product), version: strings.TrimSpace(ver), scenario: strings.TrimSpace(scenario)}
	page, err := s.ledgerPage(ctx, q, ledgerCursor{}, limit)
	return page.Items, err
}

const ledgerDefaultLimit = 50

func (s *Service) ledgerPage(ctx context.Context, q ledgerFilter, after ledgerCursor, limit int) (DeliveryLedgerPage, error) {
	if limit <= 0 || limit > httpx.MaxPageSize {
		limit = ledgerDefaultLimit
	}
	// Preserve the original NULLS LAST ordering for historical rows without a
	// timestamp. A NULL cursor time resumes inside that tail by id alone.
	rows, err := s.DB.QueryContext(ctx, `SELECT r.id, r.env_id, r.project_id, coalesce(p.name,''),
 r.product, r.version, r.scenario, coalesce(p.status,'accepted'), r.plan_digest, r.report_digest,
 r.accepted_by, r.accepted_at, r.signed_by, r.signed_at
FROM delivery_acceptance_reports r
LEFT JOIN delivery_v2_projects p ON p.id=r.project_id
WHERE (p.id IS NULL OR p.env_id=r.env_id)
 AND ($1='' OR r.env_id=$1) AND ($2='' OR r.product=$2) AND ($4='' OR r.scenario=$4)
 AND ($3='' OR r.version=$3 OR (r.scenario='rollback' AND r.snapshot_json->'rollbackVersions' @> jsonb_build_array(jsonb_build_object('version',$3::text))))
 AND ($5::text='' OR strpos(lower(r.product),lower($5))>0 OR strpos(lower(r.version),lower($5))>0 OR strpos(lower(p.name),lower($5))>0)
 AND ($6::text='' OR (r.accepted_at,r.id)<($7::timestamptz,$6)
      OR (r.accepted_at IS NULL AND ($7 IS NOT NULL OR r.id<$6)))
ORDER BY r.accepted_at DESC NULLS LAST, r.id DESC
LIMIT $8`, q.env, q.product, q.version, q.scenario, q.search, after.ID, after.At, limit+1)
	if err != nil {
		return DeliveryLedgerPage{}, err
	}
	defer rows.Close()
	page := DeliveryLedgerPage{Items: make([]LedgerEntry, 0, limit)}
	for rows.Next() {
		if len(page.Items) == limit {
			last := page.Items[limit-1]
			page.NextCursor = q.cursor(last.ID, last.AcceptedAt)
			break
		}
		var e LedgerEntry
		if err := rows.Scan(&e.ID, &e.EnvID, &e.ProjectID, &e.ProjectName,
			&e.Product, &e.Version, &e.Scenario, &e.Status, &e.PlanDigest, &e.ReportDigest,
			&e.AcceptedBy, &e.AcceptedAt, &e.SignedBy, &e.SignedAt); err != nil {
			return DeliveryLedgerPage{}, err
		}
		page.Items = append(page.Items, e)
	}
	if err := rows.Err(); err != nil {
		return DeliveryLedgerPage{}, err
	}
	return page, nil
}
