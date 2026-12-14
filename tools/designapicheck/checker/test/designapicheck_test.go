package checker_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"hiops/internal/app"
	"hiops/internal/openapi"
	"hiops/tools/designapicheck/checker"
)

func sampleOpenAPIDoc() openapi.Document {
	return openapi.Document{
		OpenAPI: "3.1.0",
		Paths: map[string]map[string]any{
			"/bootstrap": {
				"get": map[string]any{"summary": "bootstrap"},
			},
			"/login": {
				"post": map[string]any{"summary": "login"},
			},
			"/logout": {
				"post": map[string]any{"summary": "logout"},
			},
			"/me": {
				"get": map[string]any{"summary": "me"},
			},
			"/me/navigation": {
				"get": map[string]any{
					"summary": "navigation",
					"parameters": []map[string]any{
						{"name": "environment", "in": "query"},
					},
				},
			},
			"/me/permissions": {
				"get": map[string]any{"summary": "permissions"},
			},
			"/openapi.json": {
				"get": map[string]any{"summary": "openapi"},
			},
			"/environments/{project}/deploy/step-types": {
				"get": map[string]any{"summary": "step types"},
			},
			"/environments/{project}/settings": {
				"get": map[string]any{"summary": "get settings"},
				"put": map[string]any{"summary": "put settings"},
			},
			"/environments/{project}/files/{path...}": {
				"get": map[string]any{"summary": "get file"},
			},
		},
	}
}

func TestNormalizePathTemplate(t *testing.T) {
	cases := []struct {
		raw      string
		wantRel  string
		wantNorm string
	}{
		{"/api/v1", "/", "/"},
		{"/api/v1/", "/", "/"},
		{"/api/v1/me/", "/me", "/me"},
		{"/api/v1//me//navigation?environment={env}#top", "/me/navigation", "/me/navigation"},
		{"/api/v1/environments/{env}/deploy/step-types", "/environments/{env}/deploy/step-types", "/environments/{}/deploy/step-types"},
		{"/environments/{project}/files/{path...}", "/environments/{project}/files/{path...}", "/environments/{}/files/{}"},
		{"/api/v1/environments/{环境 ID}/settings", "/environments/{环境 ID}/settings", "/environments/{}/settings"},
		{"/api/v1/environments/:env/settings", "/environments/:env/settings", "/environments/{}/settings"},
	}

	for _, tc := range cases {
		rel, norm := checker.NormalizePathTemplate(tc.raw)
		if rel != tc.wantRel || norm != tc.wantNorm {
			t.Fatalf("NormalizePathTemplate(%q) = (%q, %q), want (%q, %q)", tc.raw, rel, norm, tc.wantRel, tc.wantNorm)
		}
	}
}

func TestPositiveMatchingAndNormalization(t *testing.T) {
	md := strings.Join([]string{
		"# 设计说明",
		"仅调用 `/api/v1` 和 `/api/v1/`。",
		"环境前缀 `/api/v1/environments/{env}/…` 与 `/api/v1/environments/{env}/...` 及 `/api/v1/environments/{env}/*`。",
		"| `GET /api/v1/bootstrap` | 启动接口 |",
		"| `POST /api/v1/login`、`/logout` | 登录退出 |",
		"可见性来自 `/api/v1/me/navigation?environment={env}` 与 `/permissions`。",
		"类型来自 `/api/v1/openapi.json`。",
		"步骤条件来自 `/api/v1/environments/{env}/deploy/step-types`。",
		"文件读取 `GET /api/v1/environments/{环境 ID}/files/{filepath}`。",
		"设置读写 `GET/PUT /api/v1/environments/{env}/settings`。",
		"独立方法写法 POST `/api/v1/login`。",
	}, "\n")

	rep := checker.Check("test.md", []byte(md), sampleOpenAPIDoc(), checker.Options{})
	if rep.Summary.TotalFindings != 0 {
		t.Fatalf("expected 0 findings, got %+v", rep.Findings)
	}
	if rep.Summary.PrefixOnly != 2 {
		t.Fatalf("PrefixOnly = %d, want 2", rep.Summary.PrefixOnly)
	}
	if rep.Summary.PrefixTemplates != 3 {
		t.Fatalf("PrefixTemplates = %d, want 3", rep.Summary.PrefixTemplates)
	}
	if rep.Summary.ActiveEndpoints != 11 {
		t.Fatalf("ActiveEndpoints = %d, want 11 (refs=%+v)", rep.Summary.ActiveEndpoints, rep.References)
	}
	if rep.Summary.QueryAdvisories != 0 {
		t.Fatalf("expected 0 query advisories because /me/navigation declares environment, got %+v", rep.QueryAdvisories)
	}

	// Verify shorthand expansions captured exact method/path.
	var foundLogout, foundPerms bool
	for _, r := range rep.References {
		if r.Shorthand && r.Method == "POST" && r.NormalizedPath == "/logout" && r.Line == 5 {
			foundLogout = true
		}
		if r.Shorthand && r.Method == "" && r.NormalizedPath == "/me/permissions" && r.Line == 6 {
			foundPerms = true
		}
	}
	if !foundLogout || !foundPerms {
		t.Fatalf("expected shorthand expansions for /logout and /me/permissions, got %+v", rep.References)
	}
}

func TestNegativeMissingPathMethodPrefixAndQuery(t *testing.T) {
	md := strings.Join([]string{
		"# 接口清单",
		"1. `GET /api/v1/does-not-exist`",
		"2. `DELETE /api/v1/bootstrap`",
		"3. `POST /api/v1/login`、`/ghost-logout`",
		"4. `GET/DELETE /api/v1/environments/{env}/settings`",
		"5. 前缀 `/api/v1/ghost-domain/{env}/…`",
		"6. 查询 `GET /api/v1/me/permissions?environment={env}&extra=1`",
		"```http",
		"POST /api/v1/in-fence-missing",
		"```",
	}, "\n")

	doc := sampleOpenAPIDoc()
	rep := checker.Check("neg.md", []byte(md), doc, checker.Options{})

	if rep.Summary.MissingPaths != 3 {
		t.Fatalf("MissingPaths = %d, want 3 (findings=%+v)", rep.Summary.MissingPaths, rep.Findings)
	}
	if rep.Summary.MissingMethods != 2 {
		t.Fatalf("MissingMethods = %d, want 2 (findings=%+v)", rep.Summary.MissingMethods, rep.Findings)
	}
	if rep.Summary.MissingPrefixes != 1 {
		t.Fatalf("MissingPrefixes = %d, want 1 (findings=%+v)", rep.Summary.MissingPrefixes, rep.Findings)
	}
	if rep.Summary.TotalFindings != 6 {
		t.Fatalf("TotalFindings = %d, want 6 (findings=%+v)", rep.Summary.TotalFindings, rep.Findings)
	}
	if rep.Summary.QueryAdvisories != 1 {
		t.Fatalf("QueryAdvisories = %d, want 1 (advisories=%+v)", rep.Summary.QueryAdvisories, rep.QueryAdvisories)
	}

	wantLines := []struct {
		line int
		kind checker.FindingKind
		meth string
		path string
	}{
		{2, checker.FindingMissingPath, "GET", "/does-not-exist"},
		{3, checker.FindingMissingMethod, "DELETE", "/bootstrap"},
		{4, checker.FindingMissingPath, "POST", "/ghost-logout"},
		{5, checker.FindingMissingMethod, "DELETE", "/environments/{}/settings"},
		{6, checker.FindingMissingPrefix, "", "/ghost-domain/{}/…"},
		{9, checker.FindingMissingPath, "POST", "/in-fence-missing"},
	}
	for i, w := range wantLines {
		got := rep.Findings[i]
		if got.Line != w.line || got.Kind != w.kind || got.Method != w.meth || got.NormalizedPath != w.path {
			t.Fatalf("finding[%d] = %+v, want %+v", i, got, w)
		}
	}
	if !reflect.DeepEqual(rep.Findings[1].AvailableMethods, []string{"GET"}) {
		t.Fatalf("expected available methods [GET] for /bootstrap, got %v", rep.Findings[1].AvailableMethods)
	}
	if !reflect.DeepEqual(rep.QueryAdvisories[0].MissingParams, []string{"environment", "extra"}) {
		t.Fatalf("unexpected missing query params: %v", rep.QueryAdvisories[0].MissingParams)
	}

	// With StrictQuery=true, the undeclared query params become a failing finding.
	strictRep := checker.Check("neg.md", []byte(md), doc, checker.Options{StrictQuery: true})
	if strictRep.Summary.TotalFindings != 7 {
		t.Fatalf("StrictQuery TotalFindings = %d, want 7", strictRep.Summary.TotalFindings)
	}
	if strictRep.Summary.QueryAdvisories != 0 {
		t.Fatalf("StrictQuery QueryAdvisories = %d, want 0", strictRep.Summary.QueryAdvisories)
	}
}

func TestCommentsHistoricalAndAntiMaskingGuards(t *testing.T) {
	md := strings.Join([]string{
		"# 1 注释与历史对照",
		"<!-- GET /api/v1/single-line-comment -->",
		"<!--",
		"POST /api/v1/multi-line-comment",
		"-->",
		"行内代码 `<!-- not a comment -->` 后的有效缺项 `GET /api/v1/after-literal-comment`。",
		"~~~sh",
		"# POST /api/v1/sh-comment",
		"// GET /api/v1/go-comment",
		"/* DELETE /api/v1/block-comment-1",
		"   PUT /api/v1/block-comment-2 */",
		"GET /api/v1/bootstrap // 旧注释 /api/v1/trailing-comment",
		"~~~",
		"删除线 ~~`POST /api/v1/struck-endpoint`~~ 与 ~~GET /api/v1/struck-plain~~。",
		"旧接口 `POST /api/v1/old-approval` 已取消，改为 `POST /api/v1/new-missing`。",
		"带括号标注 `POST /api/v1/legacy-batch`（2026-12-11 取消）。",
		"### 7.11 审批中心（2026-12-11 取消）",
		"原审批提交 `POST /api/v1/approvals`、`/reject` 已停用。",
		"~~~http",
		"POST /api/v1/approvals/in-revoked-fence",
		"~~~",
		"### 7.12 正常功能",
		"回到正常章节后的真实缺项 `GET /api/v1/back-in-active-section`。",
		"| `GET /api/v1/table-active-missing` | 响应里的旧字段已于 2026-12-12 取消，D28 |",
		"主动动作说明：调用 `POST /api/v1/tasks/{id}/cancel` 取消定时任务。",
		"主动动作说明：调用 `POST /api/v1/nodes/{id}/drain` 下线节点。",
	}, "\n")

	rep := checker.Check("guard.md", []byte(md), sampleOpenAPIDoc(), checker.Options{})

	if rep.Summary.Comments != 7 {
		t.Fatalf("Comments = %d, want 7 (refs=%+v)", rep.Summary.Comments, rep.References)
	}
	if rep.Summary.Historical != 7 {
		t.Fatalf("Historical = %d, want 7 (refs=%+v)", rep.Summary.Historical, rep.References)
	}

	// Exactly the 5 active missing endpoints must be caught — none masked!
	wantMissing := []struct {
		line int
		path string
	}{
		{6, "/after-literal-comment"},
		{15, "/new-missing"},
		{23, "/back-in-active-section"},
		{24, "/table-active-missing"},
		{25, "/tasks/{}/cancel"},
		{26, "/nodes/{}/drain"},
	}
	if len(rep.Findings) != len(wantMissing) {
		t.Fatalf("got %d findings %+v, want %d", len(rep.Findings), rep.Findings, len(wantMissing))
	}
	for i, w := range wantMissing {
		if rep.Findings[i].Line != w.line || rep.Findings[i].NormalizedPath != w.path {
			t.Fatalf("finding[%d] = (L%d %s), want (L%d %s)", i, rep.Findings[i].Line, rep.Findings[i].NormalizedPath, w.line, w.path)
		}
	}
}

func TestDuplicateGroupingAndDeterministicOrdering(t *testing.T) {
	md := strings.Join([]string{
		"1. `GET /api/v1/me` 与 `GET /api/v1/ghost`",
		"2. `GET /api/v1/me`",
		"3. `GET /api/v1/ghost`",
	}, "\n")

	rep := checker.Check("dup.md", []byte(md), sampleOpenAPIDoc(), checker.Options{})
	if rep.Summary.ActiveEndpoints != 4 || rep.Summary.UniqueEndpoints != 2 || rep.Summary.DuplicateRefs != 2 {
		t.Fatalf("unexpected duplicate summary: %+v", rep.Summary)
	}
	if rep.Summary.TotalFindings != 2 {
		t.Fatalf("expected both missing occurrences reported in Findings, got %+v", rep.Findings)
	}
	if rep.Findings[0].Line != 1 || rep.Findings[1].Line != 3 {
		t.Fatalf("expected missing lines [1, 3], got %+v", rep.Findings)
	}
	if rep.UniqueEndpoints[0].NormalizedPath != "/ghost" || !reflect.DeepEqual(rep.UniqueEndpoints[0].Lines, []int{1, 3}) || rep.UniqueEndpoints[0].Matched {
		t.Fatalf("unexpected unique[0]: %+v", rep.UniqueEndpoints[0])
	}
	if rep.UniqueEndpoints[1].NormalizedPath != "/me" || !reflect.DeepEqual(rep.UniqueEndpoints[1].Lines, []int{1, 2}) || !rep.UniqueEndpoints[1].Matched {
		t.Fatalf("unexpected unique[1]: %+v", rep.UniqueEndpoints[1])
	}
}

func TestCLIRunTextJSONAndExitCodes(t *testing.T) {
	dir := t.TempDir()
	okFile := filepath.Join(dir, "ok.md")
	badFile := filepath.Join(dir, "bad.md")
	queryFile := filepath.Join(dir, "query.md")

	if err := os.WriteFile(okFile, []byte("`GET /api/v1/bootstrap`\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(badFile, []byte("`POST /api/v1/not-found`\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(queryFile, []byte("`GET /api/v1/me/permissions?environment={env}`\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	collect := sampleOpenAPIDoc

	// 1. Passing text + -all
	var out, errBuf bytes.Buffer
	code := checker.Run([]string{"-doc", okFile, "-all"}, collect, &out, &errBuf)
	if code != 0 {
		t.Fatalf("expected exit 0, got %d (stderr=%s)", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "PASS designapicheck") || !strings.Contains(out.String(), "/bootstrap") {
		t.Fatalf("unexpected text output:\n%s", out.String())
	}

	// 2. Failing JSON output
	out.Reset()
	errBuf.Reset()
	code = checker.Run([]string{"-doc", badFile, "-format", "json"}, collect, &out, &errBuf)
	if code != 1 {
		t.Fatalf("expected exit 1, got %d", code)
	}
	var decoded checker.Report
	if err := json.Unmarshal(out.Bytes(), &decoded); err != nil {
		t.Fatalf("invalid json output: %v\n%s", err, out.String())
	}
	if decoded.Summary.TotalFindings != 1 || decoded.Findings[0].Line != 1 || decoded.Findings[0].Method != "POST" || decoded.Findings[0].NormalizedPath != "/not-found" {
		t.Fatalf("unexpected json report: %+v", decoded)
	}

	// 3. Query advisory default (0) vs -strict-query (1)
	out.Reset()
	errBuf.Reset()
	if code := checker.Run([]string{"-doc", queryFile}, collect, &out, &errBuf); code != 0 {
		t.Fatalf("expected exit 0 without -strict-query, got %d", code)
	}
	out.Reset()
	errBuf.Reset()
	if code := checker.Run([]string{"-doc", queryFile, "-strict-query"}, collect, &out, &errBuf); code != 1 {
		t.Fatalf("expected exit 1 with -strict-query, got %d", code)
	}

	// 4. Error exit code 2
	for _, badArgs := range [][]string{
		{"-doc", filepath.Join(dir, "missing.md")},
		{"-doc", okFile, "-format", "yaml"},
		{"-doc", okFile, "extra-arg"},
	} {
		out.Reset()
		errBuf.Reset()
		if code := checker.Run(badArgs, collect, &out, &errBuf); code != 2 {
			t.Fatalf("args %v: expected exit 2, got %d", badArgs, code)
		}
	}
}

func TestRealDesignMDMatchesCollectOpenAPIDocument(t *testing.T) {
	// Resolve repository root from tools/designapicheck/checker/test.
	designPath := filepath.Join("..", "..", "..", "..", "DESIGN.md")
	data, err := os.ReadFile(designPath)
	if err != nil {
		t.Fatalf("read DESIGN.md: %v", err)
	}

	doc := app.CollectOpenAPIDocument()
	rep := checker.Check("DESIGN.md", data, doc, checker.Options{})

	if rep.OpenAPIPaths == 0 || rep.OpenAPIOps == 0 {
		t.Fatalf("expected populated OpenAPI document, got %d paths / %d ops", rep.OpenAPIPaths, rep.OpenAPIOps)
	}
	if rep.Summary.TotalFindings != 0 {
		var buf bytes.Buffer
		checker.WriteTextReport(&buf, rep, true)
		t.Fatalf("real DESIGN.md has %d inconsistencies with CollectOpenAPIDocument:\n%s", rep.Summary.TotalFindings, buf.String())
	}
	if rep.Summary.ActiveEndpoints < 15 || rep.Summary.PrefixTemplates < 2 || rep.Summary.PrefixOnly < 6 {
		t.Fatalf("unexpected real DESIGN.md extraction counts: %+v", rep.Summary)
	}

	// Verify key real references are extracted and normalized accurately (not dropped).
	mustFind := map[string]bool{
		"POST /session/environment":              false,
		"ANY /environments/{}/deploy/step-types": false,
		"GET /bootstrap":                         false,
		"POST /login":                            false,
		"POST /logout":                           false,
		"GET /me":                                false,
		"POST /me/password":                      false,
		"GET /environments":                      false,
		"GET /me/navigation":                     false,
		"GET /me/permissions":                    false,
		"ANY /openapi.json":                      false,
	}
	for _, ue := range rep.UniqueEndpoints {
		m := ue.Method
		if m == "" {
			m = "ANY"
		}
		k := m + " " + ue.NormalizedPath
		if _, wanted := mustFind[k]; wanted {
			if !ue.Matched {
				t.Fatalf("expected %s to match OpenAPI", k)
			}
			mustFind[k] = true
		}
	}
	for k, ok := range mustFind {
		if !ok {
			t.Fatalf("missing expected real DESIGN.md endpoint %s in UniqueEndpoints", k)
		}
	}
}

func TestActionHeadingsVsRevokedSectionsContrast(t *testing.T) {
	doc := sampleOpenAPIDoc()

	// 1. Direct contrast: action heading "取消定时任务" must behave identically to "终止定时任务".
	activeAction := strings.Join([]string{
		"### 取消定时任务",
		"`POST /api/v1/tasks/{id}/cancel`",
		"### 恢复定时任务",
		"`GET /api/v1/bootstrap`",
	}, "\n")
	controlAction := strings.Join([]string{
		"### 终止定时任务",
		"`POST /api/v1/tasks/{id}/cancel`",
		"### 恢复定时任务",
		"`GET /api/v1/bootstrap`",
	}, "\n")

	for _, tc := range []struct {
		name string
		md   string
	}{
		{name: "cancel_action_heading", md: activeAction},
		{name: "stop_action_heading", md: controlAction},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rep := checker.Check(tc.name+".md", []byte(tc.md), doc, checker.Options{})
			if rep.Summary.Historical != 0 {
				t.Fatalf("expected Historical=0, got %d (refs=%+v)", rep.Summary.Historical, rep.References)
			}
			if rep.Summary.ActiveEndpoints != 2 || rep.Summary.TotalFindings != 1 {
				t.Fatalf("expected ActiveEndpoints=2 TotalFindings=1, got summary=%+v findings=%+v", rep.Summary, rep.Findings)
			}
			f := rep.Findings[0]
			if f.Line != 2 || f.Method != "POST" || f.NormalizedPath != "/tasks/{}/cancel" || f.Kind != checker.FindingMissingPath {
				t.Fatalf("unexpected finding: %+v", f)
			}

			// Verify CLI exits 1 on both active and control fixtures.
			tmp := filepath.Join(t.TempDir(), tc.name+".md")
			if err := os.WriteFile(tmp, []byte(tc.md), 0o600); err != nil {
				t.Fatal(err)
			}
			var out, errBuf bytes.Buffer
			if code := checker.Run([]string{"-doc", tmp}, func() openapi.Document { return doc }, &out, &errBuf); code != 1 {
				t.Fatalf("expected CLI exit 1, got %d\nstdout:\n%s\nstderr:\n%s", code, out.String(), errBuf.String())
			}
		})
	}

	// 2. Other active action/topic headings and action parentheticals must NOT be skipped.
	nonRevoked := strings.Join([]string{
		"### 2.2 保留、删除与聚合",
		"`DELETE /api/v1/missing/retention`",
		"### 废弃配置清理",
		"`POST /api/v1/missing/cleanup-obsolete`",
		"### 下线执行节点",
		"`POST /api/v1/missing/nodes/{id}/drain`",
		"### 已移除节点查询",
		"`GET /api/v1/missing/removed-nodes`",
		"### 定时任务（取消与恢复）",
		"`POST /api/v1/missing/schedules/{id}/cancel`",
		"### 任务操作（取消定时任务）",
		"`POST /api/v1/missing/tasks/{id}/cancel`（取消定时任务）",
		"撤销：`POST /api/v1/missing/tokens/{id}/revoke`（下线凭据）",
	}, "\n")

	nonRevokedRep := checker.Check("non-revoked.md", []byte(nonRevoked), doc, checker.Options{})
	if nonRevokedRep.Summary.Historical != 0 {
		t.Fatalf("action headings/parentheticals must not be marked historical: %+v", nonRevokedRep.References)
	}
	if nonRevokedRep.Summary.TotalFindings != 7 {
		t.Fatalf("expected all 7 missing paths caught, got %d (%+v)", nonRevokedRep.Summary.TotalFindings, nonRevokedRep.Findings)
	}

	// 3. Explicit dated/badged revoked historical headings remain classified as historical.
	revoked := strings.Join([]string{
		"### 5.33 批次编排（2026-12-11 取消）",
		"`POST /api/v1/legacy/batches`",
		"### 7.11 审批中心（2026-12-11 取消）",
		"`POST /api/v1/legacy/approvals`",
		"### 7.12 旧审核（2026-12-11 取消，D24）",
		"`GET /api/v1/legacy/reviews`",
		"### 旧接口（已废弃）",
		"`GET /api/v1/legacy/old`",
		"### 【已取消】旧队列",
		"`POST /api/v1/legacy/queue`",
		"### [Deprecated] Legacy Approvals",
		"`POST /api/v1/legacy/en-deprecated`",
		"### ~~旧版审批~~",
		"`POST /api/v1/legacy/struck-heading`",
		"### 现行接口",
		"`POST /api/v1/legacy/inline-dated`（2026-12-11 取消）",
		"`POST /api/v1/legacy/inline-badge`（已废弃）",
		"`GET /api/v1/bootstrap`",
	}, "\n")

	revokedRep := checker.Check("revoked.md", []byte(revoked), doc, checker.Options{})
	if revokedRep.Summary.TotalFindings != 0 {
		t.Fatalf("expected 0 findings for explicitly revoked historical sections, got %+v", revokedRep.Findings)
	}
	if revokedRep.Summary.Historical != 9 {
		t.Fatalf("expected Historical=9, got %d (refs=%+v)", revokedRep.Summary.Historical, revokedRep.References)
	}
	if revokedRep.Summary.ActiveEndpoints != 1 {
		t.Fatalf("expected ActiveEndpoints=1 (/bootstrap), got %d", revokedRep.Summary.ActiveEndpoints)
	}
}
