package configcenter_test

import (
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
	"time"

	"hiops/internal/testkit/sampleproduct"
)

// Only flags leave the database. No reveal endpoint, stored value or fingerprint
// is needed to distinguish preservation, replacement and accidental deletion.
type itemState struct {
	ID          string
	HasValue    *bool
	Sensitive   bool
	Description string
}

func itemPath(env string) string {
	return "/api/v1/environments/" + env + "/config-center/items"
}

func itemRequest(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, in any, status int, result any) {
	t.Helper()
	res := h.DoRaw(method, path, in, nil)
	defer res.Body.Close()
	if res.StatusCode != status {
		t.Fatalf("%s status %d, want %d", method, res.StatusCode, status)
	}
	if result != nil && json.NewDecoder(res.Body).Decode(result) != nil {
		t.Fatal("invalid response metadata")
	}
}

func itemWrite(t *testing.T, h *sampleproduct.ClusterHarness, id string, body document, want bool) string {
	t.Helper()
	method, path, status := "POST", itemPath(h.EnvID), 201
	if id != "" {
		method, path, status = "PUT", path+"/"+id, 200
	}
	var saved itemState
	itemRequest(t, h, method, path, body, status, &saved)
	if saved.ID == "" || id != "" && saved.ID != id {
		t.Fatal("wrong item identity")
	}
	if saved.HasValue == nil || *saved.HasValue != want {
		t.Errorf("%s response hasValue mismatch, want %t", method, want)
	}
	return saved.ID
}

func checkItem(t *testing.T, h *sampleproduct.ClusterHarness, id string, rev int, sensitive, set bool, description string) {
	t.Helper()
	var list struct{ Items []itemState }
	itemRequest(t, h, "GET", itemPath(h.EnvID)+"?id="+url.QueryEscape(id), nil, 200, &list)
	found := false
	for _, item := range list.Items {
		if item.ID == id {
			found = true
			if item.Sensitive != sensitive || item.HasValue == nil || *item.HasValue != set || item.Description != description {
				t.Errorf("revision %d list flags or metadata mismatch, want sensitive=%t hasValue=%t", rev, sensitive, set)
			}
		}
	}
	if !found {
		t.Fatal("item missing after save")
	}
	checkStoredItem(t, h, id, rev, sensitive, set, description)
}

func checkStoredItem(t *testing.T, h *sampleproduct.ClusterHarness, id string, rev int, sensitive, set bool, description string) {
	t.Helper()
	// Check the immutable marker and the final stored state together. For
	// an ordinary item the history must equal the stored value, even on clear.
	var stateOK, historyOK bool
	err := h.EnvDB().QueryRow(`SELECT
 (i.payload->'sensitive'=to_jsonb($4::boolean)) AND coalesce(i.payload->>'description','')=$6 AND
 CASE WHEN $4 THEN i.payload->>'value'='' AND
    coalesce(jsonb_typeof(i.payload->'secretEncB64')='string' AND i.payload->>'secretEncB64'<>'',false)=$5
 ELSE NOT (i.payload ? 'secretEncB64') AND (i.payload->>'value'<>'')=$5 END,
 h.revision=$3 AND h.body->'sensitive'=i.payload->'sensitive'
 AND NOT (h.body ?| array['secretEncB64','secretValue'])
 AND h.body->>'value'=CASE WHEN i.payload->'sensitive'='false'::jsonb THEN i.payload->>'value'
                          WHEN coalesce(i.payload->>'secretEncB64','')<>'' THEN '已设置' ELSE '未设置' END
 FROM config_items i JOIN config_item_histories h ON h.conf_id=i.id
 WHERE i.id=$1 AND h.environment_id=$2 ORDER BY h.revision DESC LIMIT 1`, id, h.EnvID, rev, sensitive, set, description).Scan(&stateOK, &historyOK)
	if err != nil {
		t.Fatal("cannot check stored state and latest history")
	}
	if !stateOK || !historyOK {
		t.Errorf("revision %d stored state as expected=%t history agrees with storage=%t", rev, stateOK, historyOK)
	}
}

func watchItemChanges(t *testing.T, db *sql.DB) {
	t.Helper()
	_, err := db.Exec(`CREATE TABLE item_changes(seq bigint GENERATED ALWAYS AS IDENTITY, item_id text, same boolean);
CREATE FUNCTION record_item_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 INSERT INTO item_changes(item_id,same)
 VALUES(NEW.id,coalesce(OLD.payload->'secretEncB64'=NEW.payload->'secretEncB64',false));
 RETURN NEW;
END $$;
CREATE TRIGGER item_compare AFTER UPDATE ON config_items
 FOR EACH ROW EXECUTE FUNCTION record_item_change()`)
	if err != nil {
		t.Fatal("cannot install test-only change observer")
	}
}

func checkItemChanges(t *testing.T, db *sql.DB, id string, expected ...bool) {
	t.Helper()
	rows, err := db.Query(`SELECT same FROM item_changes WHERE item_id=$1 ORDER BY seq`, id)
	if err != nil {
		t.Fatal("cannot query change flags")
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var same bool
		if rows.Scan(&same) != nil || count >= len(expected) {
			t.Fatal("unexpected change count")
		}
		if same != expected[count] {
			t.Errorf("update %d unchanged=%t, want %t", count+1, same, expected[count])
		}
		count++
	}
	if rows.Err() != nil || count != len(expected) {
		t.Fatal("missing change flags")
	}
}

func TestConfigItemSensitiveEditsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	watchItemChanges(t, db)
	for _, tc := range []struct {
		name   string
		fields document
	}{
		{"empty", document{"sensitive": true, "value": "", "secretValue": ""}},
		{"omitted", document{"sensitive": true}},
		{"secretOnlyEmpty", document{"sensitive": true, "secretValue": ""}},
		{"valueOnlyEmpty", document{"sensitive": true, "value": ""}},
		{"nullValues", document{"sensitive": true, "value": nil, "secretValue": nil}},
		{"metadataOnly", document{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := itemWrite(t, h, "", document{"key": tc.name, "sensitive": true, "secretValue": rand.Text()}, true)
			tc.fields["key"], tc.fields["description"] = tc.name, "edited"
			itemWrite(t, h, id, tc.fields, true)
			checkItem(t, h, id, 2, true, true, "edited")
			checkItemChanges(t, db, id, true)
		})
	}
	t.Run("explicitReplacement", func(t *testing.T) {
		id := itemWrite(t, h, "", document{"key": "replace", "sensitive": true, "secretValue": rand.Text()}, true)
		itemWrite(t, h, id, document{"key": "replace", "sensitive": true, "secretValue": rand.Text(), "value": ""}, true)
		checkItem(t, h, id, 2, true, true, "")
		itemWrite(t, h, id, document{"key": "replace", "sensitive": true, "value": rand.Text()}, true)
		checkItem(t, h, id, 3, true, true, "")
		checkItemChanges(t, db, id, false, false)
	})
	t.Run("replaceAndKeep", func(t *testing.T) {
		id := itemWrite(t, h, "", document{"key": "rotate", "sensitive": true, "value": rand.Text()}, true)
		itemWrite(t, h, id, document{"key": "rotate", "sensitive": true, "secretValue": rand.Text()}, true)
		itemWrite(t, h, id, document{"key": "rotate", "sensitive": true, "description": "kept"}, true)
		checkItem(t, h, id, 3, true, true, "kept")
		checkItemChanges(t, db, id, false, true)
	})
}

func TestConfigItemUnsetAndOrdinaryPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	t.Run("unset", func(t *testing.T) {
		id := itemWrite(t, h, "", document{"key": "unset", "sensitive": true}, false)
		checkItem(t, h, id, 1, true, false, "")
		itemWrite(t, h, id, document{"key": "unset", "sensitive": true, "value": "", "secretValue": ""}, false)
		checkItem(t, h, id, 2, true, false, "")
		itemWrite(t, h, id, document{"key": "unset", "sensitive": true, "secretValue": rand.Text()}, true)
		checkItem(t, h, id, 3, true, true, "")
	})
	t.Run("oldEmptySlot", func(t *testing.T) {
		id := itemWrite(t, h, "", document{"key": "slot", "sensitive": true}, false)
		for i, empty := range []string{`null`, `""`} {
			if _, err := h.EnvDB().Exec(`UPDATE config_items SET payload=jsonb_set(payload,'{secretEncB64}',$2::jsonb) WHERE id=$1`, id, empty); err != nil {
				t.Fatal("cannot seed empty slot")
			}
			itemWrite(t, h, id, document{"key": "slot", "sensitive": true}, false)
			checkItem(t, h, id, i+2, true, false, "")
		}
	})
	t.Run("ordinary", func(t *testing.T) {
		id := itemWrite(t, h, "", document{"key": "normal", "value": rand.Text()}, true)
		checkItem(t, h, id, 1, false, true, "")
		itemWrite(t, h, id, document{"key": "normal", "sensitive": false, "value": rand.Text(), "description": "changed"}, true)
		checkItem(t, h, id, 2, false, true, "changed")
		itemWrite(t, h, id, document{"key": "normal", "sensitive": false, "value": ""}, false)
		checkItem(t, h, id, 3, false, false, "")
	})
	t.Run("ordinaryAndSwitch", func(t *testing.T) {
		id := itemWrite(t, h, "", document{"key": "public", "value": rand.Text()}, true)
		checkItem(t, h, id, 1, false, true, "")
		itemWrite(t, h, id, document{"key": "public", "value": ""}, false)
		checkItem(t, h, id, 2, false, false, "")
		itemWrite(t, h, id, document{"key": "public", "sensitive": true, "secretValue": rand.Text()}, true)
		checkItem(t, h, id, 3, true, true, "")
		itemWrite(t, h, id, document{"key": "public", "sensitive": false, "value": rand.Text()}, true)
		checkItem(t, h, id, 4, false, true, "")
		itemWrite(t, h, id, document{"key": "public", "sensitive": true}, false)
		checkItem(t, h, id, 5, true, false, "")
	})
}

func TestConfigItemOwnershipPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	watchItemChanges(t, db)
	input := document{"key": "shared", "sensitive": true}
	seed := func(t *testing.T) string {
		return itemWrite(t, h, "", document{"key": "shared", "sensitive": true, "secretValue": rand.Text()}, true)
	}
	id := seed(t)
	t.Run("sameKeyDifferentItem", func(t *testing.T) {
		other := itemWrite(t, h, "", input, false)
		if id == other {
			t.Fatal("same key reused item")
		}
		itemWrite(t, h, other, input, false)
		checkItem(t, h, other, 2, true, false, "")
		checkItem(t, h, id, 1, true, true, "")
	})
	t.Run("differentEnvironment", func(t *testing.T) {
		var env struct{ ID string }
		itemRequest(t, h, "POST", "/api/v1/system/environments", document{"name": "other-" + rand.Text()[:8], "class": "staging", "stageRoot": t.TempDir()}, 201, &env)
		other, err := h.Server.OpenEnvironmentDB(t.Context(), env.ID)
		if err != nil {
			t.Fatal("cannot open second environment")
		}
		path := itemPath(env.ID) + "/" + id
		res := h.DoRaw("PUT", path, input, nil)
		res.Body.Close()
		var empty bool
		if other.QueryRow(`SELECT NOT EXISTS(SELECT 1 FROM config_items WHERE id=$1)
 AND NOT EXISTS(SELECT 1 FROM config_item_histories WHERE conf_id=$1)`, id).Scan(&empty) != nil || !empty || res.StatusCode != 404 {
			t.Errorf("unknown item in second environment returned %d or created state", res.StatusCode)
		}
		checkItemChanges(t, db, id)
	})
	t.Run("sameIDDifferentEnvironment", func(t *testing.T) {
		var env struct{ ID string }
		itemRequest(t, h, "POST", "/api/v1/system/environments", document{"name": "scope-" + rand.Text()[:8], "class": "staging", "stageRoot": t.TempDir()}, 201, &env)
		other, err := h.Server.OpenEnvironment(t.Context(), env.ID)
		if err != nil {
			t.Fatal("cannot open separate environment")
		}
		if _, err = other.DB.Exec(`INSERT INTO config_items(id,payload)
 VALUES($1,jsonb_build_object('id',$1::text,'appId',$2::text,'key','shared','sensitive',true))`, id, other.LegacyAppID()); err != nil {
			t.Fatal("cannot seed local ID")
		}
		var saved itemState
		itemRequest(t, h, "PUT", itemPath(env.ID)+"/"+id, input, 200, &saved)
		var unset, history bool
		if other.DB.QueryRow(`SELECT NOT (i.payload ? 'secretEncB64'), h.body->>'value'='未设置'
 FROM config_items i JOIN config_item_histories h ON h.conf_id=i.id
 WHERE i.id=$1 AND h.environment_id=$2 AND h.revision=1`, id, env.ID).Scan(&unset, &history) != nil || !unset || !history || saved.HasValue == nil || *saved.HasValue {
			t.Errorf("same ID, different environment: unset=%t history agrees=%t", unset, history)
		}
		checkItemChanges(t, db, id)
		checkItem(t, h, id, 1, true, true, "")
	})
	t.Run("ownedLabel", func(t *testing.T) {
		var label struct{ ID string }
		itemRequest(t, h, "POST", "/api/v1/environments/"+h.EnvID+"/config-center/labels", document{"name": "local"}, 201, &label)
		own := itemWrite(t, h, "", document{"key": "scoped", "sensitive": true, "labelId": label.ID, "secretValue": rand.Text()}, true)
		itemWrite(t, h, own, document{"key": "scoped", "sensitive": true}, true)
		var kept bool
		if db.QueryRow(`SELECT payload->>'labelId'=$2 AND payload->>'confId'=$2 FROM config_items WHERE id=$1`, own, label.ID).Scan(&kept) != nil || !kept {
			t.Error("omitted label lost its scope")
		}
		checkItemChanges(t, db, own, true)
		if _, err := db.Exec(`INSERT INTO config_items(id,payload)
 VALUES('old-ordinary',jsonb_build_object('paramsId','old-ordinary','key','old','confId',$1::text))`, label.ID); err != nil {
			t.Fatal("cannot seed old ordinary item")
		}
		itemWrite(t, h, "old-ordinary", document{"key": "old", "value": rand.Text()}, true)
		checkItem(t, h, "old-ordinary", 1, false, true, "")
	})
	t.Run("foreignLabel", func(t *testing.T) {
		own := seed(t)
		if _, err := db.Exec(`INSERT INTO config_labels(id,payload) VALUES('outside','{"appId":"other"}')`); err != nil {
			t.Fatal("cannot seed foreign label")
		}
		itemRequest(t, h, "PUT", itemPath(h.EnvID)+"/"+own, document{"key": "shared", "labelId": "outside", "sensitive": true}, 404, nil)
		checkItemChanges(t, db, own)
		checkItem(t, h, own, 1, true, true, "")
		itemRequest(t, h, "POST", itemPath(h.EnvID), document{"key": "fresh", "labelId": "outside", "sensitive": true}, 404, nil)
	})
	// Rows outside the current application must be absent from reads.
	// Inspect the stored fields and immutable history independently.
	checkHidden := func(t *testing.T, id string) {
		t.Helper()
		var result struct {
			Items []itemState
			Total int
		}
		itemRequest(t, h, "GET", itemPath(h.EnvID)+"?id="+url.QueryEscape(id), nil, 200, &result)
		if result.Total != 0 || result.Items == nil || len(result.Items) != 0 {
			t.Fatal("mismatched owner appeared in configuration list")
		}
		checkItemChanges(t, db, id, true)
		checkStoredItem(t, h, id, 1, true, true, "")
	}
	t.Run("missingOwner", func(t *testing.T) {
		own := seed(t)
		if _, err := db.Exec(`UPDATE config_items SET payload=payload-'appId' WHERE id=$1`, own); err != nil {
			t.Fatal("cannot seed unbound row")
		}
		itemRequest(t, h, "PUT", itemPath(h.EnvID)+"/"+own, input, 404, nil)
		checkHidden(t, own)
	})
	for _, field := range []string{"appId", "appid", "envId", "environmentId", "projectId", "id", "paramsId"} {
		t.Run(field, func(t *testing.T) {
			own := seed(t)
			_, err := db.Exec(`UPDATE config_items SET payload=payload||jsonb_build_object($2::text,'other') WHERE id=$1`, own, field)
			if err != nil {
				t.Fatal("cannot seed mismatched owner")
			}
			for _, request := range []document{input, {"key": "shared", "sensitive": true, "secretValue": rand.Text()}} {
				res := h.DoRaw("PUT", itemPath(h.EnvID)+"/"+own, request, nil)
				res.Body.Close()
				if res.StatusCode != 404 {
					t.Errorf("foreign ownership returned %d, want 404", res.StatusCode)
				}
			}
			checkHidden(t, own)
		})
	}
}

func TestItemRevisionRejectsStaleDraftPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	path := "/api/v1/environments/" + h.EnvID + "/config-center/items"
	key := "p610-1221.secret.token"
	body := map[string]any{"key": key, "sensitive": true, "secretValue": rand.Text()}
	var item struct{ ID string }
	h.API(http.MethodPost, path, body, 201, &item)
	read := func(want int, description string) {
		t.Helper()
		var page struct {
			Items []struct {
				ID, Value, Description string
				HasValue               bool
				Revision               int
			}
		}
		h.API(http.MethodGet, path, nil, 200, &page)
		for _, r := range page.Items {
			if r.ID == item.ID {
				if r.Revision != want || r.Description != description || r.Value != "" || !r.HasValue {
					t.Fatalf("wrong state at revision %d", want)
				}
				return
			}
		}
		t.Fatal("missing item")
	}
	put := func(match string, want int) {
		t.Helper()
		res := h.DoRaw(http.MethodPut, path+"/"+item.ID, body, map[string]string{"If-Match": match})
		defer res.Body.Close()
		if res.StatusCode != want {
			t.Fatalf("expected %d got %d", want, res.StatusCode)
		}
	}
	read(1, "")
	delete(body, "secretValue")
	body["description"] = "仅改说明"
	put(`"1"`, 200)
	read(2, "仅改说明")
	body["description"] = "旧稿"
	put(`"1"`, 409)
	body["secretValue"] = rand.Text()
	put(`"1"`, 409)
	put("*", 409)
	read(2, "仅改说明")
	body["description"] = "替换"
	put(`"2"`, 200)
	read(3, "替换")
}

// Hold a row lock until both HTTP writers are observably queued behind it.
// The second writer must preserve the first rotation or report a conflict.
func TestConfigItemConcurrentBlankPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	watchItemChanges(t, db)
	for _, tc := range []struct {
		name   string
		second document
		status int
	}{
		{"preserve", document{"key": "parallel", "sensitive": true, "description": "second"}, 200},
		{"overlapReplacement", document{"key": "parallel", "sensitive": true, "secretValue": rand.Text()}, 409},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := itemWrite(t, h, "", document{"key": "parallel", "sensitive": true, "secretValue": rand.Text()}, true)
			tx, err := db.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal("cannot start test transaction")
			}
			defer tx.Rollback()
			var pid int
			if tx.QueryRow(`SELECT pg_backend_pid() FROM config_items WHERE id=$1 FOR UPDATE`, id).Scan(&pid) != nil {
				t.Fatal("cannot lock fixture")
			}
			start := func(in document) <-chan int {
				result := make(chan int, 1)
				go func() {
					defer close(result)
					res := h.DoRaw("PUT", itemPath(h.EnvID)+"/"+id, in, nil)
					res.Body.Close()
					result <- res.StatusCode
				}()
				return result
			}
			waitForWriter := func(blocker int) int {
				t.Helper()
				deadline := time.Now().Add(6 * time.Second)
				for time.Now().Before(deadline) {
					var waiting int
					err := db.QueryRow(`SELECT pid FROM pg_stat_activity
 WHERE datname=current_database() AND $1::int=ANY(pg_blocking_pids(pid)) LIMIT 1`, blocker).Scan(&waiting)
					if err == nil {
						return waiting
					}
					if err != sql.ErrNoRows {
						t.Fatal("cannot observe row wait")
					}
					time.Sleep(15 * time.Millisecond)
				}
				t.Fatal("writer did not queue behind expected blocker")
				return 0
			}
			replace := start(document{"key": "parallel", "sensitive": true, "secretValue": rand.Text()})
			first := waitForWriter(pid)
			second := start(tc.second)
			waitForWriter(first)
			if tx.Commit() != nil {
				t.Fatal("cannot release test row")
			}
			a, b := <-replace, <-second
			if a != http.StatusOK || b != tc.status {
				t.Fatalf("queued updates returned %d and %d", a, b)
			}
			if b == http.StatusConflict {
				checkItemChanges(t, db, id, false)
				checkItem(t, h, id, 2, true, true, "")
			} else {
				checkItemChanges(t, db, id, false, true)
				checkItem(t, h, id, 3, true, true, "second")
			}
			t.Logf("row wait confirmed, first=%d second=%d", a, b)
		})
	}
}

func TestConfigItemHistoryRollbackPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	watchItemChanges(t, db)
	id := itemWrite(t, h, "", document{"key": "rollback", "sensitive": true, "secretValue": rand.Text()}, true)
	if _, err := db.Exec(`CREATE FUNCTION fail_history_write() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'fixture history failure'; END $$;
 CREATE TRIGGER fail_item_history BEFORE INSERT ON config_item_histories
 FOR EACH ROW EXECUTE FUNCTION fail_history_write()`); err != nil {
		t.Fatal("cannot install history fault")
	}
	itemRequest(t, h, "PUT", itemPath(h.EnvID)+"/"+id, document{"key": "rollback", "sensitive": true, "secretValue": rand.Text(), "description": "rejected"}, 500, nil)
	checkItemChanges(t, db, id)
	checkItem(t, h, id, 1, true, true, "")
}
