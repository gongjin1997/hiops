package jobsapi_test

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"hiops/internal/environment/filestore"
	"hiops/internal/httpx"
	"hiops/internal/keyring"
	"hiops/internal/keyring/rotate"
	"hiops/internal/store"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

const fileStores = "/api/v1/system/integrations/object-stores"

func bindURL(env string) string {
	return "/api/v1/environments/" + env + "/integrations/storage-bindings/file_collect"
}
func selection(id string, storeRevision, revision int) collectMap {
	return collectMap{"storeId": id, "storeRevision": storeRevision, "revision": revision}
}

func registerStorage(t *testing.T, h *sampleproduct.ClusterHarness, name string) *sampleproduct.CollectionStore {
	t.Helper()
	s := sampleproduct.NewCollectionStore(t)
	form := s.Form(h.EnvID, name)
	var entry filestore.FileStoreEntry
	header := map[string]string{httpx.IdempotencyKeyHeader: "create-" + name}
	raw := collectRequest(t, h, "POST", fileStores, form, header, 201, &entry)
	if entry.ID == "" || entry.Revision != 1 || entry.Env != h.EnvID || s.Leaks(raw) || bytes.Contains(raw, []byte("secretKey")) {
		t.Fatal("unsafe or incomplete registration")
	}
	if !bytes.Equal(raw, collectRequest(t, h, "POST", fileStores, form, header, 201, nil)) {
		t.Fatal("unstable registration replay")
	}
	s.ID = entry.ID
	return s
}

func mustBind(t *testing.T, h *sampleproduct.ClusterHarness, id string, rev, version int) {
	t.Helper()
	var out filestore.CollectionBinding
	collectRequest(t, h, "PUT", bindURL(h.EnvID), selection(id, rev, version), nil, 200, &out)
	if out.Function != "file_collect" || out.StoreID != id || out.Revision != int64(version+1) {
		t.Fatal("unexpected binding")
	}
}

func expectUnbound(t *testing.T, h *sampleproduct.ClusterHarness, p *collectionPeer) {
	t.Helper()
	before := snapshotOpsDB(t, t.Context(), h.DB)
	var denied struct {
		Error struct {
			Code    string
			Details struct{ Violations []httpx.GateViolation }
		}
	}
	body := collectMap{"hosts": []string{p.host}, "path": collectPath}
	collectRequest(t, h, "POST", collectURL(h), body, nil, 409, &denied)
	v := denied.Error.Details.Violations
	if denied.Error.Code != httpx.ErrCodeGateUnsatisfied || len(v) != 1 || v[0].Gate != "file_collect" || v[0].Code != "storage_unavailable" ||
		!strings.Contains(v[0].Message, "集成配置") || p.claim(t) != nil || before != snapshotOpsDB(t, t.Context(), h.DB) {
		t.Fatal("missing store created work or returned wrong configuration gate")
	}
}

func TestFileStoreSelectionAndSecretsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	p := newPeer(t, h, "store-authority")
	expectUnbound(t, h, p)
	var initial filestore.CollectionBinding
	path := bindURL(h.EnvID)
	collectRequest(t, h, "GET", path, nil, nil, 200, &initial)
	if initial.Revision != 0 || initial.StoreID != "" || len(initial.Stores) != 0 {
		t.Fatal("implicit binding")
	}
	a, b := registerStorage(t, h, "first"), registerStorage(t, h, "second")
	edit := a.Form(h.EnvID, "changed")
	edit["revision"] = 1
	delete(edit, "credentials")
	editPath := fileStores + "/" + a.ID
	bad := b.Form(h.EnvID, "changed")
	bad["revision"] = 1
	delete(bad, "credentials")
	collectRequest(t, h, "PUT", editPath, bad, nil, 422, nil)
	var updated filestore.FileStoreEntry
	collectRequest(t, h, "PUT", editPath, edit, nil, 200, &updated)
	if updated.Revision != 2 || updated.Name != "changed" {
		t.Fatal("credential preserving edit failed")
	}
	collectRequest(t, h, "PUT", editPath, edit, nil, 409, nil)
	var tested filestore.FileStoreTestResult
	collectRequest(t, h, "POST", editPath+"/test", collectMap{"revision": 1}, nil, 409, nil)
	collectRequest(t, h, "POST", editPath+"/test", collectMap{"revision": 2}, nil, 200, &tested)
	if !tested.Passed {
		t.Fatal("signed probe failed")
	}
	a.Fail("GET")
	raw := collectRequest(t, h, "POST", editPath+"/test", collectMap{"revision": 2}, nil, 200, &tested)
	if tested.Passed || a.Leaks(raw) || bytes.Contains(raw, []byte("synthetic storage fault")) {
		t.Fatal("unsafe test failure")
	}
	a.Fail("")
	duplicate := b.Form(h.EnvID, "CHANGED")
	collectRefused(t, h, "POST", fileStores, duplicate, "name")
	bad = b.Form(h.EnvID, "bad")
	bad["config"].(map[string]any)["endpoint"] = "http://169.254.169.254"
	collectRequest(t, h, "POST", fileStores, bad, nil, 422, nil)
	collectRequest(t, h, "PUT", path, selection(a.ID, 1, 0), nil, 409, nil)
	collectRequest(t, h, "PUT", path, collectMap{"storeId": a.ID, "storeRevision": 2}, nil, 422, nil)
	collectRequest(t, h, "PUT", path, selection(a.ID, 2, 0), nil, 200, nil)
	collectRequest(t, h, "PUT", path, selection(b.ID, 1, 0), nil, 409, nil)
	edit["revision"] = 2
	for _, method := range []string{"PUT", "DELETE"} {
		body := any(edit)
		if method == "DELETE" {
			body = collectMap{"revision": 2}
		}
		if raw := collectRequest(t, h, method, editPath, body, nil, 409, nil); !bytes.Contains(raw, []byte("环境正在用这个存储收集文件")) {
			t.Fatalf("%s of the selected store: %s", method, raw)
		}
	}
	var other struct{ ID string }
	h.API("POST", "/api/v1/system/environments", collectMap{"name": "foreign-storage", "class": "staging", "stageRoot": t.TempDir()}, 201, &other)
	collectRequest(t, h, "PUT", bindURL(other.ID), selection(a.ID, 2, 0), nil, 404, nil)
	var foreign filestore.CollectionBinding
	raw = collectRequest(t, h, "GET", bindURL(other.ID), nil, nil, 200, &foreign)
	if len(foreign.Stores) != 0 || bytes.Contains(raw, []byte(a.ID)) {
		t.Fatal("foreign candidate")
	}
	operator := collectionMember(t, h, "store-operator", "operate")
	collectRequest(t, operator, "GET", fileStores, nil, nil, 403, nil)
	collectRequest(t, operator, "POST", fileStores, b.Form(h.EnvID, "other"), nil, 403, nil)
	collectRequest(t, operator, "PUT", path, selection(b.ID, 1, 1), nil, 403, nil)
	envAdmin := collectionMember(t, h, "store-manager", "manage")
	collectRequest(t, envAdmin, "DELETE", editPath, collectMap{"revision": 2}, nil, 403, nil)
	summary := collectRequest(t, envAdmin, "GET", path, nil, nil, 200, nil)
	if bytes.Contains(summary, []byte("endpoint")) || bytes.Contains(summary, []byte("bucket")) {
		t.Fatal("unneeded storage details exposed")
	}
	mustBind(t, envAdmin, "", 0, 1)
	expectUnbound(t, h, p)
	if a.Calls("PUT")+b.Calls("PUT") != 0 {
		t.Fatal("unbound write")
	}
	var data []byte
	if err := h.DB.QueryRow(`SELECT json_build_array(
 (SELECT json_agg(s) FROM env_file_stores s),
 (SELECT json_agg(a) FROM audit_platform_logs a),
 (SELECT json_agg(a) FROM audit_env_events a),
 (SELECT json_agg(k) FROM api_idempotency_keys k))`).Scan(&data); err != nil {
		t.Fatal(err)
	}
	var items filestore.FileStoreList
	list := collectRequest(t, h, "GET", fileStores, nil, nil, 200, &items)
	if len(items.Items) != 2 {
		t.Fatal("duplicate or missing named stores")
	}
	for _, s := range []*sampleproduct.CollectionStore{a, b} {
		if s.Leaks(data) || s.Leaks(list) || s.Leaks(summary) {
			t.Fatal("credentials leaked in storage, replay, audit or view")
		}
	}
	collectRequest(t, h, "DELETE", editPath, collectMap{"revision": 2}, nil, 200, nil)
	var n int
	if err := h.DB.QueryRow("SELECT count(*) FROM env_file_stores").Scan(&n); err != nil || n != 1 {
		t.Fatal("wrong stores after edit or delete")
	}
	t.Log("pre-selection/cleared 409 with zero work, edit, stale/active reference, cross-env 404, operator 403, saved probe, audit and redaction verified")
}

func TestFileStoreConcurrentBindingPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	a, b := registerStorage(t, h, "alpha"), registerStorage(t, h, "beta")
	for version := 0; version < 2; version++ {
		start := make(chan struct{})
		statuses := make(chan int, 2)
		for _, id := range []string{a.ID, b.ID} {
			go func() {
				<-start
				res := h.DoRaw("PUT", bindURL(h.EnvID), selection(id, 1, version), nil)
				_, _ = io.Copy(io.Discard, res.Body)
				res.Body.Close()
				statuses <- res.StatusCode
			}()
		}
		close(start)
		one, two := <-statuses, <-statuses
		if !(one == 200 && two == 409 || one == 409 && two == 200) {
			t.Fatalf("concurrent binding: %d %d", one, two)
		}
	}
	var ok bool
	if err := h.DB.QueryRow(`SELECT (SELECT count(*)=2 FROM audit_env_events WHERE environment_id=$1 AND action='env.integration.store.select')
 AND (SELECT revision=2 FROM env_storage_bindings WHERE environment_id=$1)`, h.EnvID).Scan(&ok); err != nil || !ok {
		t.Fatal("wrong audit or CAS count")
	}
	t.Log("first-selection and update races: one 200 and one 409 each, two committed audits")
}

func TestFileStoreCredentialRotationPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	a := h.UseCollectionStore()
	ctx := t.Context()
	newKey := store.UID() + store.UID()
	ring, err := keyring.New("new", map[string]string{"k1": h.Server.OpsService().CredentialKey, "new": newKey})
	if err != nil {
		t.Fatal("invalid synthetic keyring")
	}
	if _, err = rotate.RotateAll(ctx, h.DB, ring, 1); err != nil {
		t.Fatal("rotate named credentials failed")
	}
	spec, err := keyring.EncodeSpec("new", map[string]string{"new": newKey})
	if err != nil {
		t.Fatal("invalid active key")
	}
	tx, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	ref, err := filestore.Selection(ctx, tx, h.EnvID, spec)
	if err != nil || ref.ID != a.ID || ref.Revision != 1 {
		t.Fatal("wrong revision or unrotated credential")
	}
	client, err := ref.Resolve(ctx, tx, h.EnvID, spec)
	if err != nil || client.Probe(ctx) != nil {
		t.Fatal("rotated secret cannot sign")
	}
	if _, err = tx.Exec(`UPDATE env_file_stores SET bucket='changed'`); err != nil {
		t.Fatal(err)
	}
	if _, err = ref.Resolve(ctx, tx, h.EnvID, spec); err == nil {
		t.Fatal("changed coordinates accepted unchanged secret")
	}
	t.Log("key rotation and signed probe with new key only, modified bucket refused")
}

func TestFileStoreChangeAtomicPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	s := registerStorage(t, h, "registered")
	path := fileStores + "/" + s.ID
	edit := s.Form(h.EnvID, "edited")
	edit["revision"] = 1
	for _, tc := range []struct {
		event, method, path string
		body                any
	}{
		{"INSERT", "POST", fileStores, s.Form(h.EnvID, "other")},
		{"UPDATE", "PUT", path, edit},
		{"DELETE", "DELETE", path, collectMap{"revision": 1}},
	} {
		t.Run(tc.method, func(t *testing.T) {
			defer testkit.SkipWrite(t, h.DB, tc.event, "env_file_stores")()
			collectRequest(t, h, tc.method, tc.path, tc.body, nil, 500, nil)
		})
	}
	if _, err := h.DB.Exec("UPDATE env_environments SET deleted_at=now() WHERE id=$1", h.EnvID); err != nil {
		t.Fatal(err)
	}
	collectRequest(t, h, "POST", fileStores, s.Form(h.EnvID, "removed"), nil, 404, nil)
	collectRequest(t, h, "PUT", path, edit, nil, 404, nil)
	var count int
	if err := h.DB.QueryRow("SELECT count(*) FROM audit_platform_logs WHERE action LIKE 'system.integration.store.%'").Scan(&count); err != nil || count != 1 {
		t.Fatalf("only initial registration should be audited: count=%d err=%v", count, err)
	}
}

func TestFileStoreEditCASAndAuditRollbackPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	s := registerStorage(t, h, "record")
	path := fileStores + "/" + s.ID
	statuses := make(chan int, 2)
	start := make(chan struct{})
	for _, name := range []string{"updated-a", "updated-b"} {
		go func() {
			body := s.Form(h.EnvID, name)
			delete(body, "credentials")
			body["revision"] = 1
			<-start
			res := h.DoRaw("PUT", path, body, nil)
			_, _ = io.Copy(io.Discard, res.Body)
			res.Body.Close()
			statuses <- res.StatusCode
		}()
	}
	close(start)
	x, y := <-statuses, <-statuses
	if !(x == 200 && y == 409 || x == 409 && y == 200) {
		t.Fatalf("concurrent edit: %d %d", x, y)
	}
	var ok bool
	if err := h.DB.QueryRow(`SELECT (SELECT count(*)=1 FROM env_file_stores)
 AND (SELECT count(*)=1 FROM audit_platform_logs WHERE action='system.integration.store.update' AND resource_id=$1)`, s.ID).Scan(&ok); err != nil || !ok {
		t.Fatal("wrong store count or duplicate update audit", err)
	}
	_, err := h.DB.Exec(`CREATE FUNCTION deny_selection_audit() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'synthetic audit failure'; END; $$;
 CREATE TRIGGER deny_selection BEFORE INSERT ON audit_env_events FOR EACH ROW
 WHEN (NEW.action='env.integration.store.select') EXECUTE FUNCTION deny_selection_audit()`)
	if err != nil {
		t.Fatal(err)
	}
	raw := collectRequest(t, h, "PUT", bindURL(h.EnvID), selection(s.ID, 2, 0), nil, 500, nil)
	if bytes.Contains(raw, []byte("synthetic")) || s.Leaks(raw) {
		t.Fatal("unsafe server error")
	}
	if err = h.DB.QueryRow(`SELECT NOT EXISTS(SELECT 1 FROM env_storage_bindings WHERE environment_id=$1)`, h.EnvID).Scan(&ok); err != nil || !ok {
		t.Fatal("binding survived audit rejection")
	}
	if _, err = h.DB.Exec("DROP TRIGGER deny_selection ON audit_env_events"); err != nil {
		t.Fatal(err)
	}
	mustBind(t, h, s.ID, 2, 0)
	t.Log("simultaneous edits produced one update, one conflict and one credential, failed audit rolled back selection")
}
