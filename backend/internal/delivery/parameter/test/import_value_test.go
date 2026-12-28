package parameter_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"hiops/internal/iam/perm"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"hiops/internal/delivery/parameter"
	"hiops/internal/httpx"
	"hiops/internal/recordformat"
	"hiops/internal/testkit/sampleproduct"
)

type importItem map[string]any

func paramRow(kind, key, value string, sensitive bool) importItem {
	row := importItem{"key": key, "value": value, "sensitive": sensitive}
	if kind == "services" {
		row["mapping"] = "sample-api"
	}
	return row
}

func importPath(env, kind string) string {
	return "/api/v1/environments/" + env + "/delivery/params/" + kind + "/import"
}

func checkImportErrors(t *testing.T, raw []byte, want ...string) {
	t.Helper()
	var envelope struct {
		Error struct {
			Code    string
			Message string
			Details struct{ Fields []httpx.FieldError }
		}
	}
	if json.Unmarshal(raw, &envelope) != nil || envelope.Error.Code != httpx.ErrCodeValidationFailed || envelope.Error.Message == "" {
		t.Fatal("expected a validation envelope")
	}
	if bytes.Contains(raw, []byte(recordformat.ParameterPrefix)) || bytes.Contains(raw, []byte("private-marker")) {
		t.Fatal("parameter value in error")
	}
	var got []string
	for _, field := range envelope.Error.Details.Fields {
		if strings.TrimSpace(field.Message) == "" {
			t.Fatal("missing field message")
		}
		got = append(got, field.Field)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("fields %v, want %v", got, want)
	}
}

// A rollback alone cannot prove that the whole batch was checked before
// opening the environment database. Fail the test on any attempted open.
func TestParamImportBeforeOpeningEnvironment(t *testing.T) {
	for _, kind := range []string{"global", "services"} {
		t.Run(kind, func(t *testing.T) {
			mux := http.NewServeMux()
			api := parameter.API{
				Routes: httpx.NewRouteRegistry(nil),
				ProjectAuth: func(http.ResponseWriter, *http.Request, perm.Level) (httpx.Actor, bool) {
					return httpx.Actor{ID: "tester"}, true
				},
				EnvDB: func(context.Context, string) (*sql.DB, error) {
					t.Fatal("batch reached environment storage")
					return nil, nil
				},
			}
			api.RegisterRoutes(mux)
			reject := func(rows []importItem, want ...string) {
				t.Helper()
				b, err := json.Marshal(map[string]any{"items": rows})
				if err != nil {
					t.Fatal(err)
				}
				req := httptest.NewRequest(http.MethodPost, importPath("sample", kind), bytes.NewReader(b))
				w := httptest.NewRecorder()
				mux.ServeHTTP(w, req)
				if w.Code != 422 {
					t.Fatalf("status %d", w.Code)
				}
				checkImportErrors(t, w.Body.Bytes(), want...)
			}
			for _, sensitive := range []bool{false, true} {
				for _, suffix := range []string{"", "YWJjZA==", "!private-marker!"} {
					reject([]importItem{paramRow(kind, "DEMO", recordformat.ParameterPrefix+suffix, sensitive)}, "items[0].value")
				}
			}
			reject([]importItem{paramRow(kind, "LARGE", strings.Repeat("大", 8193), true)}, "items[0].value")
			reject([]importItem{paramRow(kind, "NUL", "text\x00end", false)}, "items[0].value")
			duplicate := paramRow(kind, " DUP ", "second", false)
			duplicate["appid"] = "sample"
			if kind == "services" {
				duplicate["appid"] = "ALL"
				duplicate["mapping"] = " sample-api "
			}
			reject([]importItem{paramRow(kind, "DUP", "first", true), duplicate}, "items[1].key")
			bad := paramRow(kind, "", recordformat.ParameterPrefix+"private-marker", true)
			bad["appid"] = "other"
			want := []string{"items[0].appid"}
			if kind == "services" {
				bad["mapping"] = ""
				want = append(want, "items[0].mapping")
			}
			want = append(want, "items[0].key", "items[0].value", "items[2].value")
			reject([]importItem{bad, paramRow(kind, "GOOD", "ordinary", false), paramRow(kind, "OTHER", recordformat.ParameterPrefix, false)}, want...)
		})
	}
}

// Snapshot the parameter rows including values, plus the control database's
// history and import audit rows. Never print the snapshot on failure.
func importState(t *testing.T, h *sampleproduct.ClusterHarness) [3]string {
	t.Helper()
	var state [3]string
	err := h.EnvDB().QueryRowContext(t.Context(), `SELECT coalesce(jsonb_agg(to_jsonb(v) ORDER BY id),'[]')::text FROM delivery_parameters v`).Scan(&state[0])
	if err != nil {
		t.Fatal(err)
	}
	err = h.DB.QueryRowContext(t.Context(), `SELECT
 (SELECT coalesce(jsonb_agg(to_jsonb(p) ORDER BY id),'[]')::text FROM delivery_param_history p WHERE environment_id=$1),
 (SELECT coalesce(jsonb_agg(to_jsonb(a) ORDER BY id),'[]')::text FROM audit_env_events a WHERE environment_id=$1 AND action IN ('delivery.param.global.import','delivery.param.service.import'))`, h.EnvID).Scan(&state[1], &state[2])
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func importBatch(t *testing.T, h *sampleproduct.ClusterHarness, kind, requestID string, rows []importItem, status int) []byte {
	t.Helper()
	res := h.DoRaw(http.MethodPost, importPath(h.EnvID, kind), map[string]any{"items": rows}, map[string]string{"Idempotency-Key": requestID})
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != status {
		t.Fatalf("%s status %d, want %d", kind, res.StatusCode, status)
	}
	if bytes.Contains(raw, []byte("private-marker")) || bytes.Contains(raw, []byte(recordformat.ParameterPrefix)) {
		t.Fatal("request value in response")
	}
	if status == 200 {
		var out struct{ Imported int }
		if json.Unmarshal(raw, &out) != nil || out.Imported != len(rows) {
			t.Fatal("incorrect imported count")
		}
	}
	return raw
}

func TestParamImportReservedValuePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	for _, kind := range []string{"global", "services"} {
		t.Run(kind, func(t *testing.T) {
			category := strings.TrimSuffix(kind, "s")
			ordinary := []string{"v1.2.3", "release:v1:notes", "YWJjZA==", "x" + recordformat.ParameterPrefix + "text", " " + recordformat.ParameterPrefix + "text", ""}
			rows := []importItem{}
			for i, value := range ordinary {
				rows = append(rows, paramRow(kind, fmt.Sprintf("ORDINARY_%d", i), value, false))
			}
			const marker = "private-marker-clear"
			rows = append(rows, paramRow(kind, "SEALED", marker, true))
			importBatch(t, h, kind, kind+"-create", rows, 200)
			read := func(key string) (string, bool) {
				t.Helper()
				var value string
				var sensitive bool
				if err := h.EnvDB().QueryRowContext(t.Context(), `SELECT key_value,sensitive FROM delivery_parameters
      WHERE parameter_type=$1 AND key_name=$2`, category, key).Scan(&value, &sensitive); err != nil {
					t.Fatal(err)
				}
				return value, sensitive
			}
			for i, value := range ordinary {
				got, sensitive := read(fmt.Sprintf("ORDINARY_%d", i))
				if got != value || sensitive {
					t.Fatalf("ordinary value %d changed", i)
				}
			}
			sealed, sensitive := read("SEALED")
			if !sensitive || !strings.HasPrefix(sealed, recordformat.ParameterPrefix) || len(sealed) == len(recordformat.ParameterPrefix) || strings.Contains(sealed, marker) {
				t.Fatal("sensitive input not sealed")
			}
			before := importState(t, h)
			mixed := []importItem{
				paramRow(kind, "ORDINARY_0", "private-marker-update", false),
				paramRow(kind, "COPY", sealed, false),
				paramRow(kind, "NEW", "private-marker-new", true),
				paramRow(kind, "BAD", recordformat.ParameterPrefix+"!private-marker!", true),
				paramRow(kind, "SEALED", sealed, true),
				paramRow(kind, "EMPTY_SUFFIX", recordformat.ParameterPrefix, false),
			}
			for attempt := 0; attempt < 2; attempt++ {
				raw := importBatch(t, h, kind, kind+"-reject", mixed, 422)
				checkImportErrors(t, raw, "items[1].value", "items[3].value", "items[4].value", "items[5].value")
				if importState(t, h) != before {
					t.Fatal("mixed batch changed parameters, history or import audits")
				}
			}
			importBatch(t, h, kind, kind+"-preserve", []importItem{paramRow(kind, "SEALED", "", true)}, 200)
			if current, sensitive := read("SEALED"); !sensitive || current != sealed {
				t.Fatal("empty sensitive value replaced stored value")
			}
			var history, masked, audits int
			err := h.DB.QueryRowContext(t.Context(), `SELECT count(*),count(*) FILTER(WHERE sensitive AND param_key='SEALED'
      AND old_value IN ('','已设置') AND new_value='已设置'),
      (SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND action=$3 AND outcome='success')
      FROM delivery_param_history WHERE environment_id=$1 AND category=$2 AND action='import'`, h.EnvID, category, "delivery.param."+category+".import").Scan(&history, &masked, &audits)
			if err != nil || history != len(rows)+1 || masked != 2 || audits != 2 {
				t.Fatalf("history=%d masked=%d audits=%d err=%v", history, masked, audits, err)
			}
			t.Log("ordinary values unchanged, sensitive sealed and retained, mixed batch and replay both 422 with unchanged parameters, history and import audits")
		})
	}
}

func TestParamImportExistingPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	for _, kind := range []string{"global", "services"} {
		t.Run(kind, func(t *testing.T) {
			category := strings.TrimSuffix(kind, "s")
			if _, err := h.EnvDB().ExecContext(t.Context(), `INSERT INTO delivery_parameters
 (id,key_name,key_value,parameter_type,appid,mapping)
 SELECT $1||i::text,'BASE_'||i::text,'old',$1,$2,CASE WHEN $1='service' THEN 'sample-api' ELSE '' END FROM generate_series(1,5001) i`, category, h.EnvID); err != nil {
				t.Fatal(err)
			}
			importBatch(t, h, kind, kind+"-initial", []importItem{
				paramRow(kind, "ZZZ_PRIVATE", "private-marker", true),
				paramRow(kind, "ZZZ_OTHER", "private-marker", true),
			}, 200)
			var list struct {
				Items     []struct{ Key string }
				Truncated bool
			}
			h.API(http.MethodGet, strings.TrimSuffix(importPath(h.EnvID, kind), "/import"), nil, http.StatusOK, &list)
			if !list.Truncated || len(list.Items) != 5000 {
				t.Fatalf("expected partial parameter list, got %d entries truncated=%t", len(list.Items), list.Truncated)
			}
			for _, item := range list.Items {
				if strings.HasPrefix(item.Key, "ZZZ_") {
					t.Fatal("the protected entries should not be part of the client preview")
				}
			}
			before := importState(t, h)
			rows := []importItem{
				paramRow(kind, "BASE_1", "new", false),
				paramRow(kind, "ZZZ_PRIVATE", "private-marker-next", false),
				paramRow(kind, "NEW", "start", false),
				paramRow(kind, "ZZZ_OTHER", "", false),
			}
			delete(rows[3], "sensitive")
			want := []string{"items[1].sensitive", "items[3].sensitive"}
			if kind == "services" {
				rows[0]["appid"] = "ALL"
				want = append([]string{"items[0].appid"}, want...)
			}
			checkImportErrors(t, importBatch(t, h, kind, kind+"-changed", rows, 422), want...)
			if importState(t, h) != before {
				t.Fatal("conflicted batch changed parameters, history or audit")
			}
			first, second := paramRow(kind, "SAME", "first", false), paramRow(kind, "SAME", "second", false)
			if kind == "services" {
				second["mapping"] = "other"
			} else {
				second["appid"] = "ALL"
			}
			importBatch(t, h, kind, kind+"-scoped", []importItem{first, second}, 200)
			var count int
			err := h.EnvDB().QueryRowContext(t.Context(), `SELECT count(*) FROM delivery_parameters
 WHERE parameter_type=$1 AND key_name='SAME'`, category).Scan(&count)
			if err != nil || count != 2 {
				t.Errorf("independent definitions=%d err=%v", count, err)
			}
		})
	}
}

func TestParamImportPermissionFirstPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	user := *h
	user.AdminCookie, user.CSRFCookie = nil, nil
	deny := func(status int) {
		t.Helper()
		before := importState(t, h)
		for _, kind := range []string{"global", "services"} {
			rows := []importItem{paramRow(kind, "BLOCK", recordformat.ParameterPrefix+"private-marker", false)}
			raw := importBatch(t, &user, kind, fmt.Sprintf("deny-%s-%d", kind, status), rows, status)
			if bytes.Contains(raw, []byte(httpx.ErrCodeValidationFailed)) || bytes.Contains(raw, []byte("items[0].value")) {
				t.Fatal("unauthorized caller received validation details")
			}
		}
		if before != importState(t, h) {
			t.Fatal("unauthorized write")
		}
	}
	deny(401)
	var account struct {
		Account           struct{ ID string }
		TemporaryPassword string
	}
	h.API("POST", "/api/v1/accounts", map[string]any{"username": "param-reader", "name": "参数只读"}, 201, &account)
	h.API("PUT", "/api/v1/system/environments/"+h.EnvID+"/members/"+account.Account.ID, map[string]any{"level": "read"}, 200, nil)
	login := func(pass string) {
		t.Helper()
		user.AdminCookie, user.CSRFCookie = nil, nil
		res := user.DoRaw("POST", "/api/v1/login", map[string]any{"username": "param-reader", "password": pass}, nil)
		defer res.Body.Close()
		for _, cookie := range res.Cookies() {
			switch cookie.Name {
			case httpx.SessionCookieName:
				user.AdminCookie = cookie
			case httpx.CSRFCookieName:
				user.CSRFCookie = cookie
			}
		}
		if res.StatusCode != 200 || user.AdminCookie == nil || user.CSRFCookie == nil {
			t.Fatal("login failed")
		}
	}
	login(account.TemporaryPassword)
	password := "Read!9" + account.Account.ID
	res := user.DoRaw("POST", "/api/v1/me/password", map[string]any{"current": account.TemporaryPassword, "new": password}, nil)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatal("password change failed")
	}
	login(password)
	deny(403)
	t.Log("both imports denied anonymous and read-only callers before field validation")
}
