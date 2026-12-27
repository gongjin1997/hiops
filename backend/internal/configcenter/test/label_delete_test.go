package configcenter_test

import (
	"crypto/rand"
	"database/sql"
	"net/http"
	"testing"

	"hiops/internal/configcenter"
	"hiops/internal/testkit/sampleproduct"
)

func TestDeleteConfigLabelPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	labels := "/api/v1/environments/" + h.EnvID + "/config-center/labels"
	items := itemPath(h.EnvID)
	create := func(t *testing.T, name string) string {
		t.Helper()
		var label struct{ ID string }
		itemRequest(t, h, "POST", labels, document{"name": name}, 201, &label)
		if label.ID == "" {
			t.Fatal("missing label id")
		}
		return label.ID
	}
	check := func(t *testing.T, id, label string, rev int) {
		t.Helper()
		var result struct {
			Items []struct {
				ID, LabelID, ConfID string
				Revision            int
			}
			Total int
		}
		itemRequest(t, h, "GET", items+"?id="+id, nil, 200, &result)
		if result.Total != 1 || len(result.Items) != 1 || result.Items[0].ID != id || result.Items[0].LabelID != label || result.Items[0].ConfID != label || result.Items[0].Revision != rev {
			t.Errorf("wrong label or revision for %q, want %q revision %d", id, label, rev)
		}
	}
	t.Run("moveAndPreserve", func(t *testing.T) {
		label := create(t, "核心")
		other := create(t, "保留")
		watchItemChanges(t, db)
		plain := itemWrite(t, h, "", document{"key": "core.port", "value": "80", "description": "入口", "labelId": label}, true)
		sensitive := itemWrite(t, h, "", document{"key": "core.credential", "secretValue": rand.Text(), "sensitive": true, "labelId": label}, true)
		empty := itemWrite(t, h, "", document{"key": "core.unset", "sensitive": true, "labelId": label}, false)
		separate := itemWrite(t, h, "", document{"key": "core.port", "value": "81", "labelId": other}, true)
		itemRequest(t, h, "DELETE", labels+"/"+label, nil, 200, nil)
		for _, id := range []string{plain, sensitive, empty} {
			check(t, id, "default", 2)
			var history struct {
				Items []struct {
					Revision int
					Actor    string
					Body     struct {
						LabelID, LabelName, Value string
						Sensitive                 bool
					}
				}
			}
			itemRequest(t, h, "GET", items+"/"+id+"/history", nil, 200, &history)
			if len(history.Items) != 2 {
				t.Fatalf("item %s: want two revisions, got %d", id, len(history.Items))
			}
			after, before := history.Items[0], history.Items[1]
			if before.Revision != 1 || before.Body.LabelID != label || before.Body.LabelName != "核心" ||
				after.Revision != 2 || after.Body.LabelID != "default" || after.Body.LabelName != "" ||
				before.Actor == "" || after.Actor == "" {
				t.Errorf("item %s: missing or rewritten label history", id)
			}
			expected := map[string]string{plain: "80", sensitive: "已设置", empty: "未设置"}[id]
			for _, entry := range history.Items {
				if entry.Body.Value != expected || entry.Body.Sensitive != (id != plain) {
					t.Errorf("item %s revision %d: incorrect value or masking", id, entry.Revision)
				}
			}
		}
		checkStoredItem(t, h, plain, 2, false, true, "入口")
		checkStoredItem(t, h, sensitive, 2, true, true, "")
		checkStoredItem(t, h, empty, 2, true, false, "")
		checkItemChanges(t, db, sensitive, true)
		check(t, separate, other, 1)
		itemRequest(t, h, "DELETE", labels+"/"+label, nil, 404, nil)
		itemRequest(t, h, "POST", items, document{"key": "late", "labelId": label}, 404, nil)
		itemRequest(t, h, "PUT", items+"/"+plain, document{"key": "core.port", "labelId": label}, 404, nil)
		itemRequest(t, h, "GET", items+"?labelId="+label, nil, 200, nil)
	})
	t.Run("defaultCollision", func(t *testing.T) {
		label := create(t, "重名")
		own := itemWrite(t, h, "", document{"key": "same.name", "labelId": label, "value": "own"}, true)
		child := itemWrite(t, h, "", document{"key": "unrelated", "labelId": label, "value": "same"}, true)
		first := itemWrite(t, h, "", document{"key": "same.name", "value": "original"}, true)
		itemRequest(t, h, "DELETE", labels+"/"+label, nil, http.StatusConflict, nil)
		check(t, own, label, 1)
		check(t, child, label, 1)
		check(t, first, "default", 1)
		itemRequest(t, h, "DELETE", items+"/"+first, nil, 200, nil)
		itemRequest(t, h, "DELETE", labels+"/"+label, nil, 200, nil)
		check(t, own, "default", 2)
	})
	t.Run("rollback", func(t *testing.T) {
		label := create(t, "回滚")
		id := itemWrite(t, h, "", document{"key": "rollback", "labelId": label, "value": "intact"}, true)
		if _, err := db.Exec(`CREATE FUNCTION refuse_label_move() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'history unavailable'; END $$;
 CREATE TRIGGER refuse_label_move BEFORE INSERT ON config_item_histories FOR EACH ROW EXECUTE FUNCTION refuse_label_move()`); err != nil {
			t.Fatal(err)
		}
		defer db.Exec(`DROP TRIGGER refuse_label_move ON config_item_histories`)
		itemRequest(t, h, "DELETE", labels+"/"+label, nil, 500, nil)
		check(t, id, label, 1)
		var present bool
		if err := db.QueryRow("SELECT EXISTS(SELECT FROM config_labels WHERE id=$1)", label).Scan(&present); err != nil || !present {
			t.Fatal("label missing after rollback")
		}
	})
	t.Run("deploymentLock", func(t *testing.T) {
		label := create(t, "发布中")
		id := itemWrite(t, h, "", document{"key": "locked", "labelId": label, "value": "v1"}, true)
		tx, err := db.BeginTx(t.Context(), &sql.TxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if ok, err := configcenter.TryLockDeploymentConfigs(t.Context(), tx); err != nil || !ok {
			t.Fatal("failed to acquire deployment lock")
		}
		itemRequest(t, h, "DELETE", labels+"/"+label, nil, 409, nil)
		itemRequest(t, h, "PUT", items+"/"+id, document{"key": "locked", "value": "v2"}, 409, nil)
		check(t, id, label, 1)
		if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}
		itemRequest(t, h, "DELETE", labels+"/"+label, nil, 200, nil)
		check(t, id, "default", 2)
	})
}
