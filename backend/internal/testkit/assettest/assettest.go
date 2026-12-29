// Package assettest 是资产管理各组接口测试共用的请求、登录和建环境工具。
package assettest

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"hiops/internal/agentproto"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

// Raw 以 h 的身份发一次请求，正文原样发出，返回状态码和响应正文。
func Raw(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, rawBody []byte, extraHeaders map[string]string) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if rawBody != nil {
		reader = bytes.NewReader(rawBody)
	}
	req, err := http.NewRequest(method, h.HTTP.URL+path, reader)
	if err != nil {
		t.Fatalf("NewRequest %s %s: %v", method, path, err)
	}
	if rawBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if h.AdminCookie != nil {
		req.AddCookie(h.AdminCookie)
	}
	if h.CSRFCookie != nil {
		req.AddCookie(h.CSRFCookie)
		if method != http.MethodGet && method != http.MethodHead {
			req.Header.Set("X-CSRF-Token", h.CSRFCookie.Value)
		}
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	resp, err := h.HTTP.Client().Do(req)
	if err != nil {
		t.Fatalf("HTTP %s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s %s: %v", method, path, err)
	}
	return resp.StatusCode, out
}

// JSON 和 Raw 一样，正文是要编码的值；字符串和字节原样发出。
func JSON(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, payload any) (int, []byte) {
	t.Helper()
	var raw []byte
	if payload != nil {
		switch v := payload.(type) {
		case string:
			raw = []byte(v)
		case []byte:
			raw = v
		default:
			var err error
			raw, err = json.Marshal(v)
			if err != nil {
				t.Fatalf("marshal %s %s: %v", method, path, err)
			}
		}
	}
	return Raw(t, h, method, path, raw, nil)
}

// Login 新建一个账号并登录，返回换成这个身份的 h 和账号编号。
func Login(t *testing.T, h *sampleproduct.ClusterHarness, username string) (*sampleproduct.ClusterHarness, string) {
	t.Helper()
	var person struct {
		Account           struct{ ID string }
		TemporaryPassword string
	}
	h.API(http.MethodPost, "/api/v1/accounts", map[string]string{"username": username, "name": username}, http.StatusCreated, &person)
	member := *h
	member.AdminCookie, member.CSRFCookie = nil, nil
	doLogin := func(pass string) {
		member.AdminCookie, member.CSRFCookie = nil, nil
		res := member.DoRaw(http.MethodPost, "/api/v1/login", map[string]string{"username": username, "password": pass}, nil)
		defer res.Body.Close()
		for _, c := range res.Cookies() {
			switch c.Name {
			case httpx.SessionCookieName:
				member.AdminCookie = c
			case httpx.CSRFCookieName:
				member.CSRFCookie = c
			}
		}
		if res.StatusCode != http.StatusOK || member.AdminCookie == nil || member.CSRFCookie == nil {
			t.Fatalf("login %s failed: HTTP %d", username, res.StatusCode)
		}
	}
	doLogin(person.TemporaryPassword)
	permanent := "MdTest9!" + store.UID()[:16]
	member.API(http.MethodPost, "/api/v1/me/password", map[string]string{"current": person.TemporaryPassword, "new": permanent}, http.StatusOK, nil)
	doLogin(permanent)
	return &member, person.Account.ID
}

// Member 新建一个账号，给它当前环境的一级权限（read、operate、manage），返回换成这个身份的 h。
func Member(t *testing.T, h *sampleproduct.ClusterHarness, username, level string) *sampleproduct.ClusterHarness {
	t.Helper()
	member, id := Login(t, h, username)
	h.API(http.MethodPut, "/api/v1/system/environments/"+h.EnvID+"/members/"+id, map[string]string{"level": level}, http.StatusOK, nil)
	return member
}

// Environment 再建一个环境，返回它的编号。
func Environment(t *testing.T, h *sampleproduct.ClusterHarness, name string) string {
	t.Helper()
	var envResp struct {
		ID string `json:"id"`
	}
	h.API(http.MethodPost, "/api/v1/system/environments", map[string]any{
		"name":      name,
		"class":     "staging",
		"stageRoot": filepath.Join(t.TempDir(), "stage-"+name),
	}, http.StatusCreated, &envResp)
	if envResp.ID == "" {
		t.Fatalf("expected non-empty environment id for %s", name)
	}
	return envResp.ID
}

// SchemaTypes 取接口文档里一个字段的类型，写成单个和写成数组的都返回数组。
func SchemaTypes(v any) []string {
	switch tv := v.(type) {
	case string:
		return []string{tv}
	case []string:
		return append([]string(nil), tv...)
	case []any:
		out := make([]string, 0, len(tv))
		for _, item := range tv {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

// FieldsEnvelope 是带逐字段原因的 422 响应。
type FieldsEnvelope struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Details struct {
			Fields []httpx.FieldError `json:"fields"`
		} `json:"details"`
	} `json:"error"`
}

// RequireFields 要求响应是 422、逐字段说明了原因，并且没有把 echo 里的内容带回来。
func RequireFields(t *testing.T, status int, raw []byte, forbiddenEcho []string, wantFields ...string) []httpx.FieldError {
	t.Helper()
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("HTTP status = %d, want 422; body=%s", status, string(raw))
	}
	bodyStr := string(raw)
	for _, secret := range forbiddenEcho {
		if secret != "" && strings.Contains(bodyStr, secret) {
			t.Fatalf("422 response echoed sensitive/raw value %q: %s", secret, bodyStr)
		}
	}
	var env FieldsEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode 422 body: %v (raw=%s)", err, bodyStr)
	}
	if env.Error.Code != httpx.ErrCodeValidationFailed {
		t.Fatalf("error.code = %q, want %q (raw=%s)", env.Error.Code, httpx.ErrCodeValidationFailed, bodyStr)
	}
	if len(env.Error.Details.Fields) == 0 {
		t.Fatalf("expected non-empty details.fields, got %s", bodyStr)
	}
	got := make([]string, 0, len(env.Error.Details.Fields))
	for _, f := range env.Error.Details.Fields {
		if strings.TrimSpace(f.Field) == "" || strings.TrimSpace(f.Message) == "" {
			t.Fatalf("invalid field error entry %+v in %s", f, bodyStr)
		}
		got = append(got, f.Field)
	}
	for _, wf := range wantFields {
		if !slices.Contains(got, wf) {
			t.Fatalf("missing field %q in details.fields=%v (raw=%s)", wf, got, bodyStr)
		}
	}
	return env.Error.Details.Fields
}

// Refuse 发一次应当被拒绝的请求，检查状态码，并且响应里有这些文字。
func Refuse(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, payload any, status int, wants ...string) {
	t.Helper()
	got, raw := JSON(t, h, method, path, payload)
	if got != status {
		t.Fatalf("%s %s：HTTP %d，应为 %d：%s", method, path, got, status, raw)
	}
	for _, want := range wants {
		if !strings.Contains(string(raw), want) {
			t.Errorf("%s %s 没有说明“%s”：%s", method, path, want, raw)
		}
	}
}

// Audits 数出当前环境某个动作的审计条数，action 可以带 LIKE 的通配符。
func Audits(t *testing.T, h *sampleproduct.ClusterHarness, action string) (n int) {
	t.Helper()
	if err := h.DB.QueryRow(`SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND action LIKE $2`, h.EnvID, action).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Node 登记一个已经领到凭据的执行节点，返回编号和凭据。
func Node(t *testing.T, h *sampleproduct.ClusterHarness, name, address string) (id, token string) {
	t.Helper()
	id, token = store.UID(), store.UID()
	if _, err := h.DB.Exec(`INSERT INTO node_agents(id,environment_id,name,address,token_hash,last_seen) VALUES($1,$2,$3,$4,$5,now())`,
		id, h.EnvID, name, address, store.TokenDigest(token)); err != nil {
		t.Fatal(err)
	}
	return id, token
}

// Report 以节点的身份上报一次主机情况。
func Report(t *testing.T, h *sampleproduct.ClusterHarness, id, token string, snapshot agentproto.InventorySnapshot, status int) {
	t.Helper()
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	node := *h
	node.AdminCookie, node.CSRFCookie = nil, nil
	if got, body := Raw(t, &node, http.MethodPost, agentproto.InventoryPath, raw, map[string]string{"X-Node-ID": id, "Authorization": "Bearer " + token}); got != status {
		t.Fatalf("上报返回 HTTP %d，应为 %d：%s", got, status, body)
	}
}

// RefuseSkippedDelete simulates a database accepting the statement but leaving
// the locked row intact. The caller retries normally after this check.
func RefuseSkippedDelete(t *testing.T, h *sampleproduct.ClusterHarness, path, table, action string) {
	t.Helper()
	db := h.EnvDB()
	before := Audits(t, h, action)
	resume := SkipWrite(t, db, "DELETE", table)
	status, _ := JSON(t, h, http.MethodDelete, path, nil)
	resume()
	if count := Audits(t, h, action) - before; status != http.StatusInternalServerError || count != 0 {
		t.Errorf("skipped delete on %s: HTTP %d, extra audits %d", table, status, count)
	}
}

// SkipWrite makes the test database skip a write until the returned function runs.
func SkipWrite(t *testing.T, db *sql.DB, event, table string) func() {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), `CREATE FUNCTION skip_asset_write() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
 CREATE TRIGGER skip_asset_write BEFORE `+event+` ON `+table+` FOR EACH ROW EXECUTE FUNCTION skip_asset_write()`); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), `DROP TRIGGER skip_asset_write ON `+table+`; DROP FUNCTION skip_asset_write()`); err != nil {
			t.Fatal(err)
		}
	}
}
