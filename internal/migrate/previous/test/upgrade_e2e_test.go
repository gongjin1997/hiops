package previous_test

import (
	"bufio"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/lib/pq"

	"hiops/internal/app"
	"hiops/internal/audit"
	"hiops/internal/delivery/wire"
	"hiops/internal/environment"
	"hiops/internal/iam"
	"hiops/internal/migrate/previous"
)

func createIsolatedDatabase(t *testing.T, prefix string) (*sql.DB, string) {
	t.Helper()
	rawDSN := strings.TrimSpace(os.Getenv("HIOPS_TEST_DATABASE_URL"))
	if rawDSN == "" {
		t.Skip("HIOPS_TEST_DATABASE_URL is not set")
	}
	adminDB, err := sql.Open("postgres", rawDSN)
	if err != nil {
		t.Fatal(err)
	}
	var b [6]byte
	_, _ = rand.Read(b[:])
	dbName := prefix + "_" + hex.EncodeToString(b[:])
	if _, err := adminDB.Exec("CREATE DATABASE " + pq.QuoteIdentifier(dbName)); err != nil {
		adminDB.Close()
		t.Fatalf("CREATE DATABASE %s: %v", dbName, err)
	}
	u, err := url.Parse(rawDSN)
	if err != nil {
		adminDB.Close()
		t.Fatal(err)
	}
	u.Path = "/" + dbName
	q := u.Query()
	q.Del("search_path")
	u.RawQuery = q.Encode()
	dsn := u.String()

	db, err := sql.Open("postgres", dsn)
	if err != nil {
		adminDB.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Close()
		_, _ = adminDB.Exec(`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname=$1 AND pid <> pg_backend_pid()`, dbName)
		_, _ = adminDB.Exec("DROP DATABASE IF EXISTS " + pq.QuoteIdentifier(dbName))
		adminDB.Close()
	})
	return db, dsn
}

var copyHeaderRe = regexp.MustCompile(`^COPY\s+([a-zA-Z0-9_]+)\.([a-zA-Z0-9_]+)\s*\(([^)]+)\)\s+FROM\s+stdin;$`)

func loadSanitizedBaselineSQL(t *testing.T, db *sql.DB) {
	t.Helper()
	samplePath := filepath.Join("testdata", "previous-sanitized.sql")
	f, err := os.Open(samplePath)
	if err != nil {
		t.Fatalf("open sanitized sample %s: %v", samplePath, err)
	}
	defer f.Close()

	// Use a single dedicated connection so session-level SET statements (search_path, etc.) persist across statements.
	ctx := t.Context()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("acquire db conn: %v", err)
	}
	defer conn.Close()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 256*1024), 16*1024*1024)

	var stmt strings.Builder
	inDollar := false
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := sc.Text()
		trimmed := strings.TrimSpace(line)

		if !inDollar && stmt.Len() == 0 {
			if trimmed == "" || strings.HasPrefix(trimmed, "--") || strings.HasPrefix(trimmed, `\restrict`) || strings.HasPrefix(trimmed, `\unrestrict`) {
				continue
			}
			if m := copyHeaderRe.FindStringSubmatch(trimmed); m != nil {
				schema, table := m[1], m[2]
				rawCols := strings.Split(m[3], ",")
				cols := make([]string, len(rawCols))
				for i, c := range rawCols {
					cols[i] = strings.Trim(strings.TrimSpace(c), `"`)
				}
				tx, err := conn.BeginTx(ctx, nil)
				if err != nil {
					t.Fatalf("line %d begin copy %s.%s: %v", lineNo, schema, table, err)
				}
				copyStmt, err := tx.PrepareContext(ctx, pq.CopyInSchema(schema, table, cols...))
				if err != nil {
					_ = tx.Rollback()
					t.Fatalf("line %d prepare copy %s.%s: %v", lineNo, schema, table, err)
				}
				for sc.Scan() {
					lineNo++
					dataLine := sc.Text()
					if dataLine == `\.` {
						break
					}
					parts := strings.Split(dataLine, "\t")
					vals := make([]any, len(parts))
					for i, p := range parts {
						if p == `\N` {
							vals[i] = nil
						} else {
							vals[i] = unescapePgCopyText(p)
						}
					}
					if _, err := copyStmt.ExecContext(ctx, vals...); err != nil {
						_ = copyStmt.Close()
						_ = tx.Rollback()
						t.Fatalf("line %d copy row %s.%s: %v", lineNo, schema, table, err)
					}
				}
				if _, err := copyStmt.ExecContext(ctx); err != nil {
					_ = copyStmt.Close()
					_ = tx.Rollback()
					t.Fatalf("line %d flush copy %s.%s: %v", lineNo, schema, table, err)
				}
				if err := copyStmt.Close(); err != nil {
					_ = tx.Rollback()
					t.Fatalf("line %d close copy %s.%s: %v", lineNo, schema, table, err)
				}
				if err := tx.Commit(); err != nil {
					t.Fatalf("line %d commit copy %s.%s: %v", lineNo, schema, table, err)
				}
				continue
			}
		}

		// Toggle $$ dollar-quote parity (odd count on line flips state).
		if strings.Count(line, "$$")%2 == 1 {
			inDollar = !inDollar
		}
		stmt.WriteString(line)
		stmt.WriteByte('\n')

		if !inDollar && strings.HasSuffix(trimmed, ";") {
			sqlText := strings.TrimSpace(stmt.String())
			stmt.Reset()
			if sqlText == "" {
				continue
			}
			// Ignore SET search_path = '' from pg_dump at the end so subsequent queries use public cleanly,
			// while still running it during dump execution.
			if _, err := conn.ExecContext(ctx, sqlText); err != nil {
				t.Fatalf("line %d exec SQL failed: %v\nSQL:\n%s", lineNo, err, sqlText)
			}
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan %s: %v", samplePath, err)
	}
	if _, err := conn.ExecContext(ctx, `SELECT pg_catalog.set_config('search_path', 'public', false)`); err != nil {
		t.Fatalf("restore search_path: %v", err)
	}
}

func unescapePgCopyText(s string) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			switch s[i] {
			case 'b':
				b.WriteByte('\b')
			case 'f':
				b.WriteByte('\f')
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 't':
				b.WriteByte('\t')
			case 'v':
				b.WriteByte('\v')
			case '\\':
				b.WriteByte('\\')
			default:
				b.WriteByte('\\')
				b.WriteByte(s[i])
			}
		} else {
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

func TestUpgradeFromPreviousSanitizedBaselineAndResumePostgres(t *testing.T) {
	ctx := t.Context()
	db, dsn := createIsolatedDatabase(t, "hiops_prev")
	loadSanitizedBaselineSQL(t, db)

	// Create an isolated target business DB containing a legacy sql_version table (方案 5.6).
	targetDB, targetDSN := createIsolatedDatabase(t, "hiops_target")
	if _, err := targetDB.ExecContext(ctx, `
CREATE TABLE sql_version (
  sql_version text PRIMARY KEY,
  file_name text NOT NULL DEFAULT '',
  shasum text NOT NULL DEFAULT '',
  execute_type text NOT NULL DEFAULT '',
  execute_date text NOT NULL DEFAULT ''
);
INSERT INTO sql_version(sql_version, file_name, shasum, execute_type, execute_date)
VALUES ('1.0.0', 'init.sql', 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', 'manual', '2026-12-01');
`); err != nil {
		t.Fatalf("seed target DB sql_version: %v", err)
	}

	backupDir := t.TempDir()
	envFile := filepath.Join(t.TempDir(), "previous.env")
	const testAK, testSK = "legacy-ak-123", "legacy-sk-super-secret-xyz"
	envContent := strings.Join([]string{
		"LIVEOPS_LISTEN=:17880",
		"LIVEOPS_SECURE_COOKIE=true",
		"LIVEOPS_OBS=true",
		"LIVEOPS_OBS_ENDPOINT=https://s3.example.internal",
		"LIVEOPS_OBS_BUCKET=hiops-deploy",
		"LIVEOPS_OBS_SIGNATURE=v4",
		"LIVEOPS_OBS_ACCESS_KEY=" + testAK,
		"LIVEOPS_OBS_SECRET_KEY=" + testSK,
		"LIVEOPS_OUTBOUND_STRICT=true",
		"LIVEOPS_OUTBOUND_ALLOWLIST=https://api.partner.example",
		"LIVEOPS_OPERATION_LOG_DAYS=90",
		"LIVEOPS_SALT_ERROR_KEYWORDS=Traceback,Minion did not return",
		`LIVEOPS_UPSTREAMS={"billing":"https://billing.example.internal"}`,
		`LIVEOPS_SEND_API_ALLOWLIST=["https://api.partner.example/v1","http://insecure.invalid"]`,
		`LIVEOPS_STACK_STATUS_REGISTRATIONS=[{"environment":"main","appId":"hiops","nodeId":"n1","hostName":"web-1","address":"10.0.0.10","port":8080,"processRule":"java","id":"missing-tpl"}]`,
		"LIVEOPS_IAC_URL=http://retired-iac.local",
		"LIVEOPS_SERVICE_CATALOG_URL=http://retired-catalog.local",
	}, "\n")
	if err := os.WriteFile(envFile, []byte(envContent), 0600); err != nil {
		t.Fatal(err)
	}

	credKey := strings.Repeat("7b", 32)
	auditSigner, err := audit.ParseAuditSigner(strings.Repeat("3c", 32), false, "")
	if err != nil {
		t.Fatal(err)
	}
	audit.SetActiveAuditSigner(auditSigner)
	t.Cleanup(func() { audit.SetActiveAuditSigner(nil) })

	// Phase A: Simulate crash right after step 2 (schema_upgrade) to prove resumable checkpointing!
	sentinelErr := errors.New("simulated power loss after step 2")
	_, err = previous.Run(ctx, db, previous.Options{
		BackupDir:       backupDir,
		PreviousEnvFile: envFile,
		InstalledEnv:    "main",
		InstalledAppID:  "hiops",
		CredentialKey:   credKey,
		TargetDBURLs:    []string{targetDSN},
		AfterStepHook: func(step string) error {
			if step == "2_schema_upgrade" {
				return sentinelErr
			}
			return nil
		},
	})
	if !errors.Is(err, sentinelErr) {
		t.Fatalf("expected simulated crash after step 2, got: %v", err)
	}

	// Phase B: Resume from checkpoint with same backupDir — steps 1 & 2 MUST be skipped (resumed=true) and steps 3..8 succeed!
	rep, err := previous.Run(ctx, db, previous.Options{
		BackupDir:       backupDir,
		PreviousEnvFile: envFile,
		InstalledEnv:    "main",
		InstalledAppID:  "hiops",
		CredentialKey:   credKey,
		TargetDBURLs:    []string{targetDSN},
	})
	if err != nil {
		t.Fatalf("resumed upgrade failed: %v", err)
	}
	t.Logf("Previous-sanitized full upgrade PASS: runId=%s v125=%dms exportedTables=%d droppedRetired=%d leftovers=%d",
		rep.RunID, rep.V125AuditPartitionMs, len(rep.ExportedTables), len(rep.DroppedRetiredTables), len(rep.Leftovers))

	if !rep.Verification.Passed || len(rep.Verification.RemainingLegacyTables) > 0 || len(rep.Verification.RemainingLegacyEnvSchemas) > 0 {
		t.Fatalf("verification failed: %+v", rep.Verification)
	}
	if len(rep.Steps) != 8 || !rep.Steps[0].Resumed || !rep.Steps[1].Resumed || rep.Steps[2].Resumed {
		t.Fatalf("expected steps 1-2 resumed and step 3 fresh, got steps: %+v", rep.Steps)
	}
	if len(rep.ExportedTables) < 5 {
		t.Fatalf("expected retired tables exported from previous-sanitized.sql, got %d", len(rep.ExportedTables))
	}
	if rep.DeletedLegacyBuiltins == 0 {
		t.Fatalf("expected unreferenced legacy vendor builtins deleted from sys_data_dictionary_t, got 0")
	}

	// Verify hiops.yaml.draft contains NO plaintext secrets and lists discarded keys.
	draftRaw, err := os.ReadFile(rep.ConfigMigration.DraftConfigPath)
	if err != nil {
		t.Fatalf("read draft yaml: %v", err)
	}
	if strings.Contains(string(draftRaw), testSK) || strings.Contains(string(draftRaw), testAK) {
		t.Fatalf("hiops.yaml.draft must never contain plaintext secrets")
	}
	if len(rep.ConfigMigration.DiscardedKeys) < 2 {
		t.Fatalf("expected retired IAC/service-catalog keys in discardedKeys, got %+v", rep.ConfigMigration.DiscardedKeys)
	}
	if rep.ConfigMigration.ImportedAPICallRules != 1 {
		t.Fatalf("expected 1 valid sendAPI allowlist rule imported (and 1 invalid recorded as leftover), got %d", rep.ConfigMigration.ImportedAPICallRules)
	}
	if rep.ConfigMigration.UnimportedStackItems != 1 {
		t.Fatalf("expected 1 unmatched stack status rule recorded as leftover, got %d", rep.ConfigMigration.UnimportedStackItems)
	}

	// Verify imported integration is readable by environment.ResolveObjectStore.
	if _, ok := environment.ResolveObjectStore(ctx, db, credKey, "main"); !ok {
		t.Fatal("expected imported object_store integration to resolve from DB")
	}

	// Verify target DB sql_version was renamed to hiops_sql_versions with rows preserved.
	var targetVerCount int
	if err := targetDB.QueryRowContext(ctx, `SELECT count(*) FROM hiops_sql_versions WHERE sql_version='1.0.0'`).Scan(&targetVerCount); err != nil || targetVerCount != 1 {
		t.Fatalf("expected target DB hiops_sql_versions row preserved, got count=%d err=%v", targetVerCount, err)
	}
	var oldTargetExists bool
	if err := targetDB.QueryRowContext(ctx, `SELECT to_regclass('sql_version') IS NOT NULL`).Scan(&oldTargetExists); err != nil || oldTargetExists {
		t.Fatalf("expected legacy target table sql_version removed, exists=%t err=%v", oldTargetExists, err)
	}

	// The persisted reports must contain the verification step, not just the preceding seven.
	checkReports := func(got *previous.Report) {
		t.Helper()
		raw, err := os.ReadFile(got.JSONReportPath)
		if err != nil {
			t.Fatal(err)
		}
		var disk previous.Report
		if err := json.Unmarshal(raw, &disk); err != nil {
			t.Fatal(err)
		}
		if len(disk.Steps) != 8 || len(got.Steps) != 8 || disk.RunID != got.RunID || !disk.FinishedAt.Equal(got.FinishedAt) || !disk.Verification.Passed {
			t.Fatalf("persisted report: steps=%d, want 8 with matching run and finish time", len(disk.Steps))
		}
		html, err := os.ReadFile(got.HTMLReportPath)
		if err != nil || !strings.Contains(string(html), got.RunID) {
			t.Fatalf("invalid HTML report: %v", err)
		}
		for i, step := range got.Steps {
			summary, err := json.Marshal(step.Summary)
			if err != nil {
				t.Fatal(err)
			}
			var matches bool
			err = db.QueryRowContext(ctx, `SELECT EXISTS (
 SELECT 1 FROM upgrade_migration_checkpoints WHERE run_id=$1 AND step=$2
 AND status='completed' AND duration_ms=$3 AND summary=$4::jsonb)`,
				got.RunID, step.Step, step.DurationMs, string(summary)).Scan(&matches)
			if err != nil || !matches {
				t.Fatalf("database checkpoint %s does not match the report: %v", step.Step, err)
			}
			saved := disk.Steps[i]
			row := fmt.Sprintf("<tr><td>%s</td><td>completed</td><td>%d</td><td>%t</td></tr>", step.Step, step.DurationMs, step.Resumed)
			if saved.Step != step.Step || saved.Status != "completed" || saved.DurationMs != step.DurationMs || saved.Resumed != step.Resumed || strings.Count(string(html), row) != 1 {
				t.Fatalf("step %d differs in persisted reports", i+1)
			}
		}
		last := disk.Steps[7]
		if last.Step != "8_verify_and_report" || last.Resumed || last.Summary["passed"] != true {
			t.Fatal("verification is missing or stale")
		}
	}
	checkReports(rep)

	// Verify platform audit event recorded.
	var auditCnt int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM audit_platform_logs WHERE action='system.upgrade.from_previous' AND resource_id=$1`, rep.RunID).Scan(&auditCnt); err != nil || auditCnt != 1 {
		t.Fatalf("expected signed platform audit for upgrade run, got cnt=%d err=%v", auditCnt, err)
	}

	// Previous builds had no database record for the export. A resume must
	// restore it from the file without exporting already removed data again.
	if _, err := db.ExecContext(ctx, `DELETE FROM upgrade_migration_checkpoints WHERE run_id=$1 AND step=$2`, rep.RunID, rep.Steps[0].Step); err != nil {
		t.Fatal(err)
	}

	// Phase C: Idempotent re-run must succeed cleanly.
	rep2, err := previous.Run(ctx, db, previous.Options{
		BackupDir:       backupDir,
		PreviousEnvFile: envFile,
		InstalledEnv:    "main",
		InstalledAppID:  "hiops",
		CredentialKey:   credKey,
		TargetDBURLs:    []string{targetDSN},
	})
	if err != nil || !rep2.Verification.Passed {
		t.Fatalf("idempotent re-run failed: err=%v verification=%+v", err, rep2.Verification)
	}

	checkReports(rep2)

	// Phase D: Boot full app.Server on the upgraded DB and verify /api/v1/system/upgrade-leftovers!
	srv, err := app.New(ctx, db, app.Options{
		EnvironmentDSN: dsn,
		Delivery:       wire.Options{CredentialKey: credKey},
		AdminPassword:  "UpgradedAdmin!2026",
		AuditSigner:    auditSigner,
	})
	if err != nil {
		t.Fatalf("app.New on upgraded previous-sanitized DB failed: %v", err)
	}
	defer srv.Close()

	ts := httptest.NewServer(srv.Handler(nil))
	defer ts.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}

	// Reset sample_admin password via real iam.AdminResetPassword so we exercise full HTTP login & leftovers API on the upgraded DB.
	var resetPass string
	if _, err := iam.AdminResetPassword(ctx, db, "sample_admin", func(pw string) error {
		resetPass = pw
		return nil
	}); err != nil {
		t.Fatalf("AdminResetPassword(sample_admin): %v", err)
	}
	loginBody, _ := json.Marshal(map[string]string{"username": "sample_admin", "password": resetPass})
	resp, err := client.Post(ts.URL+"/api/v1/login", "application/json", strings.NewReader(string(loginBody)))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login as sample_admin on upgraded DB failed status=%d", resp.StatusCode)
	}

	// Complete mandatory first-login password change after AdminResetPassword (P4-02 / P4-18).
	uParsed, _ := url.Parse(ts.URL)
	csrfToken := func() string {
		for _, c := range jar.Cookies(uParsed) {
			if c.Name == "hiops_csrf" {
				return c.Value
			}
		}
		return ""
	}
	chBody, _ := json.Marshal(map[string]string{"current": resetPass, "new": "UpgradedAdmin-NewPass!2026"})
	chReq, err := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/me/password", strings.NewReader(string(chBody)))
	if err != nil {
		t.Fatal(err)
	}
	chReq.Header.Set("Content-Type", "application/json")
	chReq.Header.Set("X-CSRF-Token", csrfToken())
	chResp, err := client.Do(chReq)
	if err != nil {
		t.Fatal(err)
	}
	chResp.Body.Close()
	if chResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/me/password status=%d", chResp.StatusCode)
	}
	// Password change revokes prior sessions (P4-02); log in again with the new password.
	loginBody2, _ := json.Marshal(map[string]string{"username": "sample_admin", "password": "UpgradedAdmin-NewPass!2026"})
	resp2, err := client.Post(ts.URL+"/api/v1/login", "application/json", strings.NewReader(string(loginBody2)))
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("re-login after password change failed status=%d", resp2.StatusCode)
	}

	lResp, err := client.Get(ts.URL + "/api/v1/system/upgrade-leftovers")
	if err != nil {
		t.Fatal(err)
	}
	defer lResp.Body.Close()
	if lResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/system/upgrade-leftovers status=%d", lResp.StatusCode)
	}
	var listBody struct {
		UnresolvedCount int64 `json:"unresolvedCount"`
		Items           []struct {
			ID int64 `json:"id"`
		} `json:"items"`
	}
	if err := json.NewDecoder(lResp.Body).Decode(&listBody); err != nil {
		t.Fatal(err)
	}
	if listBody.UnresolvedCount == 0 || len(listBody.Items) == 0 {
		t.Fatalf("expected unresolved leftovers visible in API, got %+v", listBody)
	}
	// Resolve the first leftover via POST /api/v1/system/upgrade-leftovers/{id}/resolve with CSRF token.
	reqResolve, err := http.NewRequest(http.MethodPost, fmt.Sprintf("%s/api/v1/system/upgrade-leftovers/%d/resolve", ts.URL, listBody.Items[0].ID), strings.NewReader(`{"note":"已核对并确认"}`))
	if err != nil {
		t.Fatal(err)
	}
	reqResolve.Header.Set("Content-Type", "application/json")
	reqResolve.Header.Set("X-CSRF-Token", csrfToken())
	rResp, err := client.Do(reqResolve)
	if err != nil {
		t.Fatal(err)
	}
	rResp.Body.Close()
	if rResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/system/upgrade-leftovers/%d/resolve status=%d", listBody.Items[0].ID, rResp.StatusCode)
	}
	_ = context.Background()
}
