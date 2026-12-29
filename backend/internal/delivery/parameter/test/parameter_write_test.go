package parameter_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"hiops/internal/delivery/parameter"
	"hiops/internal/keyring"
	"hiops/internal/recordformat"
	"hiops/internal/testkit/sampleproduct"
)

func TestParameterProtectedEditPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	for _, kind := range []string{"global", "services"} {
		t.Run(kind, func(t *testing.T) {
			base := strings.TrimSuffix(importPath(h.EnvID, kind), "/import")
			type result struct {
				ID, Value           string
				Sensitive, HasValue bool
			}
			save := func(id string, row importItem, field string) result {
				t.Helper()
				method, path, status := http.MethodPost, base, 201
				if id != "" {
					method, path, status = http.MethodPut, base+"/"+id, 200
				}
				if field != "" {
					status = 422
				}
				res := h.DoRaw(method, path, row, nil)
				defer res.Body.Close()
				raw, err := io.ReadAll(res.Body)
				if err != nil || res.StatusCode != status {
					t.Fatalf("%s status=%d want %d", kind, res.StatusCode, status)
				}
				if bytes.Contains(raw, []byte("private-marker")) || bytes.Contains(raw, []byte(recordformat.ParameterPrefix)) {
					t.Fatal("protected value in response")
				}
				if field != "" {
					checkImportErrors(t, raw, field)
					return result{}
				}
				var out result
				if err := json.Unmarshal(raw, &out); err != nil || out.ID == "" || (id != "" && out.ID != id) {
					t.Fatal("wrong write result")
				}
				return out
			}
			checkValue := func(id, expect string) {
				t.Helper()
				var value result
				h.API("POST", base+"/"+id+"/reveal", map[string]string{"reason": "参数回归"}, 200, &value)
				if value.Value != expect {
					t.Fatal("saved value changed")
				}
			}
			start := paramRow(kind, "PROTECTED", "private-marker-a", true)
			first := save("", start, "")
			if !first.Sensitive || !first.HasValue || first.Value != "" {
				t.Fatal("missing protected flags")
			}
			edit := paramRow(kind, "PROTECTED", "", true)
			edit["description"] = "edited"
			save(first.ID, edit, "")
			checkValue(first.ID, "private-marker-a")
			before := importState(t, h)
			save("", paramRow(kind, "PROTECTED", "unprotected", false), "sensitive")
			omitted := paramRow(kind, "PROTECTED", "unprotected", false)
			delete(omitted, "sensitive")
			save(first.ID, omitted, "sensitive")
			save(first.ID, paramRow(kind, "PROTECTED", "", false), "value")
			save(first.ID, paramRow(kind, "PROTECTED", recordformat.ParameterPrefix+"private-marker", false), "value")
			if kind == "global" {
				edit["appid"] = "ALL"
			} else {
				edit["mapping"] = "second"
			}
			save(first.ID, edit, "value")
			if importState(t, h) != before {
				t.Fatal("invalid edit changed storage or history")
			}
			checkValue(first.ID, "private-marker-a")
			edit["value"] = "private-marker-b"
			save(first.ID, edit, "")
			checkValue(first.ID, "private-marker-b")
			other := save("", paramRow(kind, "OTHER", "existing", false), "")
			collision := paramRow(kind, "OTHER", "private-marker-c", true)
			save(first.ID, collision, "key")
			checkValue(first.ID, "private-marker-b")
			save(other.ID, paramRow(kind, "OTHER", "", true), "")
			checkValue(other.ID, "existing")
			// An explicit change with replacement text is independent of the old protected value.
			edit["sensitive"], edit["value"] = false, "replacement"
			if got := save(first.ID, edit, ""); got.Sensitive || got.Value != "replacement" {
				t.Fatal("ordinary replacement not returned")
			}
			var count int
			if err := h.DB.QueryRowContext(t.Context(), `SELECT count(*) FROM delivery_param_history WHERE environment_id=$1
 AND (old_value LIKE '%private-marker%' OR new_value LIKE '%private-marker%')`, h.EnvID).Scan(&count); err != nil || count != 0 {
				t.Errorf("invalid history entries=%d err=%v", count, err)
			}
		})
	}
}

// The list must mask protected input even with a stale flag. Reveal only
// opens the current envelope with the correct key and parameter binding.
func TestParameterRevealScopePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := strings.TrimSuffix(importPath(h.EnvID, "global"), "/import")
	seal := func(key, name string) string {
		t.Helper()
		b, err := keyring.SealCredential(key, parameter.SecretOwner("global", h.EnvID, "", name), "private-marker")
		if err != nil {
			t.Fatal(err)
		}
		return recordformat.ParameterPrefix + base64.RawStdEncoding.EncodeToString(b)
	}
	sealed := seal(sampleproduct.CredentialKey, "PORT")
	for _, tc := range []struct {
		value     string
		sensitive bool
		status    int
		want      string
	}{
		{"8080", false, 200, "8080"},
		{sealed, true, 200, "private-marker"},
		{sealed, false, 200, "private-marker"},
		{recordformat.V1().Envelope.Parameter + strings.TrimPrefix(sealed, recordformat.ParameterPrefix), false, 422, ""},
		{seal(sampleproduct.CredentialKey, "OTHER"), true, 422, ""},
		{seal(strings.Repeat("6b", 32), "PORT"), true, 422, ""},
		{recordformat.ParameterPrefix + "***", true, 422, ""},
		{"private-marker", true, 422, ""},
	} {
		if _, err := h.EnvDB().ExecContext(t.Context(), `INSERT INTO delivery_parameters(id,key_name,key_value,parameter_type,appid,sensitive)
   VALUES('p','PORT',$1,'global',$2,$3) ON CONFLICT(id) DO UPDATE SET key_value=excluded.key_value,sensitive=excluded.sensitive`, tc.value, h.EnvID, tc.sensitive); err != nil {
			t.Fatal(err)
		}
		var list parameter.DeliveryParamPage
		h.API(http.MethodGet, base, nil, 200, &list)
		if len(list.Items) != 1 || (tc.value != "8080" && (!list.Items[0].Sensitive || list.Items[0].Value != "")) {
			t.Fatal("parameter list returned protected data")
		}
		var result parameter.RevealParamResponse
		h.API(http.MethodPost, base+"/p/reveal", map[string]string{"reason": "范围校验"}, tc.status, &result)
		if result.Value != tc.want {
			t.Fatal("unexpected reveal result")
		}
	}
}

func TestParameterWriteAtomicPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	if _, err := h.EnvDB().ExecContext(t.Context(), `
 CREATE FUNCTION omit_parameter_change() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN
   IF NEW.key_name='OMIT' AND NEW.description='blocked' THEN RETURN NULL; END IF;
   RETURN NEW;
 END $$;
 CREATE TRIGGER omit_parameter_change BEFORE UPDATE OR INSERT ON delivery_parameters
 FOR EACH ROW EXECUTE FUNCTION omit_parameter_change()`); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"global", "services"} {
		t.Run(kind, func(t *testing.T) {
			importBatch(t, h, kind, kind+"-base", []importItem{paramRow(kind, "OLD", "old", false)}, 200)
			rows := []importItem{
				paramRow(kind, "OLD", "updated", false),
				paramRow(kind, "NEW", "private-marker", true),
				paramRow(kind, "OMIT", "other", false),
			}
			rows[2]["description"] = "blocked"
			for _, phase := range []string{"insert", "update"} {
				if phase == "update" {
					importBatch(t, h, kind, kind+"-add", []importItem{paramRow(kind, "OMIT", "prior", false)}, 200)
				}
				before := importState(t, h)
				importBatch(t, h, kind, kind+"-blocked-"+phase, rows, 500)
				if importState(t, h) != before {
					t.Errorf("%s wrote partial batch or emitted history", phase)
				}
			}
			rows[2]["description"] = "ok"
			importBatch(t, h, kind, kind+"-final", rows, 200)
			var stored int
			category := strings.TrimSuffix(kind, "s")
			if err := h.EnvDB().QueryRowContext(t.Context(), `SELECT count(*) FROM delivery_parameters
 WHERE parameter_type=$1 AND
 ((key_name='OLD' AND key_value='updated') OR (key_name='NEW' AND sensitive) OR (key_name='OMIT' AND key_value='other'))`, category).Scan(&stored); err != nil || stored != 3 {
				t.Fatalf("mixed batch writes=%d err=%v", stored, err)
			}
		})
	}
}

func TestParameterWriteWaitPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx := t.Context()
	for _, kind := range []string{"global", "services"} {
		t.Run(kind, func(t *testing.T) {
			// A writer commits a protected row while an earlier preview is being submitted.
			tx, err := h.EnvDB().BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			category := strings.TrimSuffix(kind, "s")
			if _, err := tx.ExecContext(ctx, `INSERT INTO delivery_parameters
 (id,key_name,key_value,parameter_type,appid,mapping,sensitive)
 VALUES('changed-'||$1::text,'CHANGED','opaque',$1,$2,CASE WHEN $1='service' THEN 'sample-api' ELSE '' END,true)`, category, h.EnvID); err != nil {
				t.Fatal(err)
			}
			reply := make(chan *http.Response, 1)
			go func() {
				reply <- h.DoRaw(http.MethodPost, importPath(h.EnvID, kind), map[string]any{"items": []importItem{
					paramRow(kind, "NEW", "fresh", false), paramRow(kind, "CHANGED", "private-marker", false),
				}}, nil)
			}()
			deadline := time.Now().Add(10 * time.Second)
			for {
				var waiting bool
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM pg_locks l WHERE l.locktype='relation' AND l.relation='delivery_parameters'::regclass AND NOT l.granted AND pg_backend_pid()=ANY(pg_blocking_pids(l.pid)))`).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				if waiting {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("no concurrent write waited on the parameter lock")
				}
				time.Sleep(10 * time.Millisecond)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			select {
			case res := <-reply:
				defer res.Body.Close()
				raw, err := io.ReadAll(res.Body)
				if err != nil || res.StatusCode != 422 {
					t.Fatalf("stale preview status=%d err=%v", res.StatusCode, err)
				}
				checkImportErrors(t, raw, "items[1].sensitive")
			case <-time.After(10 * time.Second):
				t.Fatal("parameter request did not resume after commit")
			}
			var n int
			if err := h.EnvDB().QueryRowContext(ctx, `SELECT count(*) FROM delivery_parameters
 WHERE parameter_type=$1 AND (key_name='NEW' OR (key_name='CHANGED' AND (NOT sensitive OR key_value<>'opaque')))`, category).Scan(&n); err != nil || n != 0 {
				t.Fatalf("stale preview changed rows=%d err=%v", n, err)
			}
		})
	}
}

func TestParameterScopeEndpointsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	for _, kind := range []string{"global", "services"} {
		t.Run(kind, func(t *testing.T) {
			base := strings.TrimSuffix(importPath(h.EnvID, kind), "/import")
			filter, service, category := "appid=all", "", "global"
			row := paramRow(kind, "SCOPE_CHECK", "private-marker", true)
			row["appid"] = "ALL"
			if kind == "services" {
				filter, service, category = "mapping=sample-api", "sample-api", "service"
			}
			var saved parameter.DeliveryParamView
			h.API("POST", base, row, 201, &saved)
			var page parameter.DeliveryParamPage
			h.API("GET", base+"?q=SCOPE_CHECK&"+filter, nil, 200, &page)
			if page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != saved.ID || page.Items[0].Mapping != service || !page.Items[0].Sensitive || !page.Items[0].HasValue || page.Items[0].Value != "" {
				t.Fatal("list should return the redacted item in its own scope")
			}
			for _, bad := range []string{"q=x&q=y", filter + "&" + filter, "q=%zz", "limit=1", "appid=ALL&mapping=sample-api"} {
				h.API("GET", base+"?"+bad, nil, 400, nil)
			}
			for _, query := range []string{"%25", "SCOPE%25CHECK", "SC_PE_CHECK"} {
				var none parameter.DeliveryParamPage
				h.API("GET", base+"?q="+query+"&"+filter, nil, 200, &none)
				if none.Items == nil || len(none.Items) != 0 || none.Total != 0 {
					t.Fatalf("搜索按字面匹配 %q，共 %d 条", query, none.Total)
				}
			}
			path := base + "/" + saved.ID
			resp := h.DoRaw("POST", path+"/reveal", map[string]int{"reason": 1}, nil)
			raw, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil || resp.StatusCode != 400 || !json.Valid(raw) || bytes.Contains(raw, []byte("private-marker")) {
				t.Fatal("invalid input must produce a single error response")
			}
			var events int
			if err := h.DB.QueryRowContext(t.Context(), `SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND action='delivery.param.reveal' AND outcome='success'`, h.EnvID).Scan(&events); err != nil || events != 0 {
				t.Fatalf("invalid reveal recorded as successful: %d %v", events, err)
			}
			h.API("DELETE", path, nil, 200, nil)
			h.API("DELETE", path, nil, 404, nil)
			history := strings.TrimSuffix(base, kind) + "history?key=SCOPE_CHECK&category=" + category + "&limit=1"
			var first, second parameter.ParamHistoryPage
			h.API("GET", history, nil, 200, &first)
			if len(first.Items) != 1 || first.NextCursor == "" {
				t.Fatal("missing deletion page or cursor")
			}
			item := first.Items[0]
			if item.Scope != "ALL" || item.ServiceName != service || item.Action != "delete" || !item.Sensitive || item.OldValue == "" || strings.Contains(item.OldValue, "private-marker") {
				t.Fatal("wrong scope or unredacted deletion history")
			}
			h.API("GET", history+"&before="+first.NextCursor, nil, 200, &second)
			if len(second.Items) != 1 || second.Items[0].ID == item.ID || second.Items[0].Action == "delete" || second.NextCursor != "" {
				t.Fatal("second page must contain the original write exactly once")
			}
			h.API("GET", history+"&q=changed&before="+first.NextCursor, nil, 400, nil)
			h.API("GET", history+"&before=bad", nil, 400, nil)
			var empty parameter.ParamHistoryPage
			h.API("GET", history+"&q=SCOPE%25CHECK", nil, 200, &empty)
			if empty.Items == nil || len(empty.Items) > 0 || empty.NextCursor != "" {
				t.Fatalf("历史搜索把百分号当作通配符")
			}
			var literal parameter.ParamHistoryPage
			h.API("GET", history+"&q=scope_check", nil, 200, &literal)
			if len(literal.Items) != 1 || literal.Items[0].ID != item.ID || literal.NextCursor == "" {
				t.Fatal("历史搜索应忽略大小写并保留翻页")
			}

		})
	}
}
