package templateusage_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"hiops/internal/app"
	"hiops/internal/deploy/api/templateusage"
	"hiops/internal/openapi"
	"hiops/internal/testkit/sampleproduct"
)

type editorRow struct {
	ID, Version, Revision string
	DeployCount           *int64
	UpdatedByName         *string
}

func editorList(t *testing.T, h *sampleproduct.ClusterHarness) []editorRow {
	t.Helper()
	raw := read(t, h, path(h)+"?limit=200", 200)
	for _, key := range []string{`"updatedBy"`, `"lastUpdateBy"`, `"lasteUpdateBy"`, `"username"`, "hidden-login", "unlisted-user", `"updatedByName":null`} {
		if bytes.Contains(raw, []byte(key)) {
			t.Fatal("unexpected identity data")
		}
	}
	var result struct{ Items []editorRow }
	if json.Unmarshal(raw, &result) != nil || result.Items == nil {
		t.Fatal("invalid template list")
	}
	for _, row := range result.Items {
		if row.Revision == "" || row.DeployCount == nil || row.UpdatedByName != nil && strings.TrimSpace(*row.UpdatedByName) == "" {
			t.Fatal("list projection changed")
		}
	}
	return result.Items
}

func TestTemplateUpdaterBoundedPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	fixture(t, db, `INSERT INTO iam_users(id,username,name,password_hash)
 SELECT 'fixture-'||n,'hidden-login-'||n,'维护员'||n,'fixture' FROM generate_series(1,205)n`)
	fixture(t, db, `INSERT INTO iam_memberships(environment_id,user_id,role,level)
 SELECT $1,'fixture-'||n,'operator','operate' FROM generate_series(1,205)n`, h.EnvID)
	fixture(t, db, `INSERT INTO deploy_templates(family,id,payload)
 SELECT 'dp_appmodel_t','row-'||n,jsonb_build_object('appId',$1::text,'version','v2','deployNum',n,
 'updatedBy','fixture-'||n,'lastUpdateBy','fixture-'||n)
 FROM generate_series(1,205)n ORDER BY n`, h.EnvServer().LegacyAppID())
	rows := editorList(t, h)
	if len(rows) != 200 {
		t.Fatal("page length")
	}
	for i, r := range rows {
		n := 205 - i
		if r.ID != fmt.Sprintf("row-%d", n) || r.Version != "v2" || *r.DeployCount != int64(n) || r.UpdatedByName == nil || *r.UpdatedByName != fmt.Sprintf("维护员%d", n) {
			t.Fatal("wrong editor, version, order or count", i)
		}
	}
	t.Log("evidence 205 distinct editors, one GET returns 200 current-version names in original order with matching counts")
}

func seedEditors(t *testing.T, h *sampleproduct.ClusterHarness) {
	t.Helper()
	db := h.EnvDB()
	fixture(t, db, `INSERT INTO iam_users(id,username,name,password_hash) VALUES
 ('fixture-editor','hidden-login-a','林小明','fixture'),
 ('fixture-twin','hidden-login-b','林小明','fixture'),
 ('fixture-author','hidden-login-c','另一位成员','fixture'),
 ('fixture-other','hidden-login-d','private-marker','fixture'),
 ('fixture-inactive','hidden-login-e','private-marker','fixture'),
 ('fixture-blank','hidden-login-f','  ','fixture'),
 ('fixture-id','hidden-login-g','0123456789abcdef0123456789abcdef','fixture'),
 ('fixture-login','hidden-login-h',' HIDDEN-LOGIN-H ','fixture'),
 ('fixture-value','hidden-login-i','fixture-value','fixture'),
 ('fixture-embedded','hidden-login-k','姓名 abcdef0123456789abcdef0123456789','fixture'),
 ('fixture-blank-cf','hidden-login-l',chr(8203),'fixture'),
 ('fixture-bidi','hidden-login-m','姓名'||chr(8238),'fixture'),
 ('fixture-scrub','hidden-login-n',chr(9)||'hidden-login-n','fixture'),
 ('unlisted-user','hidden-login-j','private-marker','fixture');
 UPDATE iam_users SET account_status='disabled' WHERE id='fixture-inactive'`)
	fixture(t, db, `INSERT INTO iam_memberships(environment_id,user_id,role,level)
 SELECT CASE WHEN id='fixture-other' THEN 'main' ELSE $1 END,id,'viewer','read'
 FROM iam_users WHERE username LIKE 'hidden-login-%' AND id<>'unlisted-user'`, h.EnvID)
}

func TestTemplateUpdaterSourcesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedEditors(t, h)
	db := h.EnvDB()
	local := h.EnvServer().LegacyAppID()
	fixture(t, db, `INSERT INTO deploy_template_versions(id,payload) VALUES
 ('parent',jsonb_build_object('appId',$1::text,'updatedBy','fixture-author','latestVersion','v2','versions',jsonb_build_array(
 jsonb_build_object('appId',$1::text,'amVersion','v1','updatedBy','fixture-author'),
 jsonb_build_object('appId',$1::text,'amVersion','v2','deployNum',5,'updatedBy','fixture-editor','createdBy','fixture-author')))),
 ('no-editor',jsonb_build_object('appId',$1::text,'updatedBy','fixture-editor','latestVersion','v2','versions',jsonb_build_array(
 jsonb_build_object('appId',$1::text,'amVersion','v1','updatedBy','fixture-editor'),
 jsonb_build_object('appId',$1::text,'amVersion','v2','createdBy','fixture-editor')))),
 ('disagree',jsonb_build_object('appId',$1::text,'latestVersion','v2','versions',jsonb_build_array(
 jsonb_build_object('appId',$1::text,'version','v2','updatedBy','fixture-author'))))`, local)
	cases := map[string]string{
		"embedded":      `{"updatedBy":"fixture-embedded"}`,
		"blank-cf":      `{"updatedBy":"fixture-blank-cf"}`,
		"bidi":          `{"updatedBy":"fixture-bidi"}`,
		"control-login": `{"updatedBy":"fixture-scrub"}`,
		"primary":       `{"updatedBy":"fixture-editor","lastUpdateBy":"fixture-editor"}`,
		"twin":          `{"updatedBy":"fixture-twin"}`,
		"old":           `{"lasteUpdateBy":"fixture-author"}`,
		"legacy":        `{"lastUpdateBy":"fixture-editor","lasteUpdateBy":"fixture-editor"}`,
		"disagree":      `{"updatedBy":"fixture-editor"}`,
		"conflict":      `{"updatedBy":"fixture-author","lastUpdateBy":"fixture-editor"}`,
		"old-conflict":  `{"lastUpdateBy":"fixture-author","lasteUpdateBy":"fixture-editor"}`,
		"absent":        `{"createdBy":"fixture-author","createBy":"fixture-author"}`,
		"spoof":         `{"updatedByName":"private-marker","steps":[{"type":"startStep","config":{}}]}`,
		"cross":         `{"updatedBy":"fixture-other"}`,
		"not-a-member":  `{"updatedBy":"unlisted-user"}`,
		"inactive":      `{"updatedBy":"fixture-inactive"}`,
		"missing":       `{"updatedBy":"missing-account","lastUpdateBy":"fixture-editor"}`,
		"bad":           `{"updatedBy":false,"lastUpdateBy":"fixture-editor"}`,
		"no-trim":       `{"updatedBy":" fixture-editor "}`,
		"login-ref":     `{"updatedBy":"hidden-login-a"}`,
		"name-ref":      `{"updatedBy":"林小明"}`,
		"empty":         `{"updatedBy":"fixture-blank"}`,
		"opaque":        `{"updatedBy":"fixture-id"}`,
		"self":          `{"updatedBy":"fixture-value"}`,
		"login":         `{"updatedBy":"fixture-login"}`,
		"missing-app":   `{"appId":"","updatedBy":"fixture-editor"}`,
		"wrong-app":     `{"appId":"foreign","updatedBy":"fixture-editor"}`,
		"wrong-env":     `{"environmentId":"foreign","updatedBy":"fixture-editor"}`,
	}
	for id, fields := range cases {
		fixture(t, db, `INSERT INTO deploy_templates(family,id,payload)
 VALUES('dp_appmodel_t',$1,jsonb_build_object('appId',$2::text,'version','v2')||$3::jsonb)`, id, local, fields)
	}
	want := map[string]string{"parent": "林小明", "primary": "林小明", "twin": "林小明", "old": "另一位成员", "legacy": "林小明"}
	rows := editorList(t, h)
	if len(rows) != len(cases) {
		t.Fatal("visibility", len(rows))
	}
	for _, r := range rows {
		if r.ID == "wrong-app" || r.ID == "wrong-env" || r.Version != "v2" {
			t.Fatal("scope or version")
		}
		if name, known := want[r.ID]; known {
			if r.UpdatedByName == nil || *r.UpdatedByName != name {
				t.Fatal("missing or wrong name", r.ID)
			}
			delete(want, r.ID)
		} else if r.UpdatedByName != nil {
			t.Fatal("untrusted name", r.ID)
		}
	}
	if len(want) > 0 {
		t.Fatal("missing rows")
	}
	for _, suffix := range []string{"", "/versions", "/versions/v2", "/export"} {
		if bytes.Contains(read(t, h, path(h)+"/parent"+suffix, 200), []byte("updatedByName")) {
			t.Fatal("list field on detail or version")
		}
	}
	t.Log("evidence primary, both old aliases, same-name IDs, current-only, source conflicts, inactive, unknown, malformed, foreign, creator and input fields, no raw identity fallback")
}

func TestTemplateUpdaterMemberScopePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	seedEditors(t, h)
	check := func(env, viewer, want string) {
		t.Helper()
		tx, err := db.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		names, err := templateusage.MemberNames(t.Context(), tx, env, viewer, []string{"fixture-editor", "fixture-editor", "fixture-other", "unlisted-user"})
		if err != nil || names["fixture-editor"] != want || len(names) > 1 || names["unlisted-user"] != "" || names["fixture-other"] != "" {
			t.Fatal("member visibility", err)
		}
	}
	check(h.EnvID, "fixture-author", "林小明")
	check(h.EnvID, "unlisted-user", "")
	check("main", "fixture-other", "")
	fixture(t, db, `UPDATE iam_users SET name='林晓明' WHERE id='fixture-editor'`)
	check(h.EnvID, "fixture-author", "林晓明")
	fixture(t, db, `DELETE FROM iam_memberships WHERE user_id='fixture-editor' AND environment_id=$1`, h.EnvID)
	check(h.EnvID, "fixture-author", "")
	t.Log("evidence reader visibility, unresolved viewer, DB namespace mismatch, current display name, target membership revoked")
}

func TestTemplateUpdaterContractPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	var live openapi.Document
	h.API("GET", "/api/v1/openapi.json", nil, 200, &live)
	for _, doc := range []openapi.Document{live, app.CollectOpenAPIDocument()} {
		var obj struct {
			Properties map[string]struct{ Type string }
			Required   []string
		}
		raw, _ := json.Marshal(doc.Components.Schemas["DeployTemplateListItem"])
		if json.Unmarshal(raw, &obj) != nil || obj.Properties["updatedByName"].Type != "string" || len(obj.Required) != 3 || !slices.Contains(obj.Required, "deployCount") || !slices.Contains(obj.Required, "name") || !slices.Contains(obj.Required, "steps") {
			t.Fatal("list contract")
		}
		raw, _ = json.Marshal(doc.Components.Schemas["DeployTemplate"])
		if bytes.Contains(raw, []byte("updatedByName")) {
			t.Fatal("detail contract")
		}
	}
	t.Log("evidence runtime and offline optional updatedByName string, deployCount remains required")
}
