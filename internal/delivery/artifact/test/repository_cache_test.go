package artifact_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"hiops/internal/delivery/artifact"
	"hiops/internal/delivery/wire"
	"hiops/internal/keyring"
	"hiops/internal/software"
	"hiops/internal/store"
)

func TestDeriveObjectStoreCachePathValidationAndIsolation(t *testing.T) {
	t.Cleanup(func() { software.SetStagingDirectory("") })
	rootA := filepath.Join(t.TempDir(), "inst-a", "custom-cache-root")
	rootB := filepath.Join(t.TempDir(), "inst-b", "object-store-cache")

	// Explicit custom ObjectStoreCacheRoot is preserved verbatim (never appends
	// object-store-cache again and is immune to global staging dir mutations).
	software.SetStagingDirectory(filepath.Join(t.TempDir(), "unrelated-global-stage"))
	gotA, err := artifact.DeriveObjectStoreCachePath(wire.Options{ObjectStoreCacheRoot: rootA}, "main", "store001")
	if err != nil {
		t.Fatalf("derive inst-a: %v", err)
	}
	wantA := filepath.Join(rootA, "main", "store001")
	if gotA != wantA {
		t.Fatalf("inst-a derived=%q, want %q", gotA, wantA)
	}
	if strings.Contains(gotA, "/srv/salt/image") {
		t.Fatalf("unexpected legacy hardcoded path: %q", gotA)
	}

	gotB, err := artifact.DeriveObjectStoreCachePath(wire.Options{ObjectStoreCacheRoot: rootB}, "staging", "store001")
	if err != nil {
		t.Fatalf("derive inst-b: %v", err)
	}
	if gotB != filepath.Join(rootB, "staging", "store001") || gotB == gotA {
		t.Fatalf("inst-b derived=%q (inst-a=%q)", gotB, gotA)
	}

	// Path traversal segments in environment/store IDs are hashed safely inside rootA.
	escaped, err := artifact.DeriveObjectStoreCachePath(wire.Options{ObjectStoreCacheRoot: rootA}, "../../etc", "../evil/id")
	if err != nil {
		t.Fatalf("derive traversal segment: %v", err)
	}
	rel, err := filepath.Rel(rootA, escaped)
	if err != nil || strings.HasPrefix(rel, "..") {
		t.Fatalf("derived path escaped rootA: root=%q got=%q rel=%q err=%v", rootA, escaped, rel, err)
	}

	// Empty stageDir pins immediately to the default per-user staging root,
	// unaffected by process-global software.SetStagingDirectory before or after.
	wantDefaultRoot := filepath.Join(os.TempDir(), "hiops-downloads-"+strconv.Itoa(os.Geteuid()), wire.ObjectStoreCacheSubdir)
	software.SetStagingDirectory(filepath.Join(t.TempDir(), "other-before"))
	pinnedDefault := wire.ObjectStoreCacheRootFromStageDir("")
	if pinnedDefault != wantDefaultRoot {
		t.Fatalf("ObjectStoreCacheRootFromStageDir(\"\")=%q, want %q", pinnedDefault, wantDefaultRoot)
	}
	if wsDefault := wire.ObjectStoreCacheRootFromStageDir("   "); wsDefault != wantDefaultRoot {
		t.Fatalf("ObjectStoreCacheRootFromStageDir(whitespace)=%q, want %q", wsDefault, wantDefaultRoot)
	}
	software.SetStagingDirectory(filepath.Join(t.TempDir(), "other-after"))
	gotPinned, err := artifact.DeriveObjectStoreCachePath(wire.Options{ObjectStoreCacheRoot: pinnedDefault}, "main", "store-def")
	if err != nil {
		t.Fatalf("derive pinned default: %v", err)
	}
	if want := filepath.Join(wantDefaultRoot, "main", "store-def"); gotPinned != want {
		t.Fatalf("pinned default derived=%q, want %q", gotPinned, want)
	}

	// Switching between unconfigured and explicit stage_dir keeps derived paths isolated.
	explicitStage := filepath.Join(t.TempDir(), "nested", "..", "explicit-stage") + "/"
	explicitRoot := wire.ObjectStoreCacheRootFromStageDir(explicitStage)
	wantExplicitRoot := filepath.Join(filepath.Clean(explicitStage), wire.ObjectStoreCacheSubdir)
	if explicitRoot != wantExplicitRoot {
		t.Fatalf("explicit root=%q, want %q", explicitRoot, wantExplicitRoot)
	}
	gotExplicit, err := artifact.DeriveObjectStoreCachePath(wire.Options{ObjectStoreCacheRoot: explicitRoot}, "main", "store-def")
	if err != nil || gotExplicit != filepath.Join(wantExplicitRoot, "main", "store-def") || gotExplicit == gotPinned {
		t.Fatalf("explicit derived=%q (pinned=%q) err=%v", gotExplicit, gotPinned, err)
	}

	// Stage dirs that clean to filesystem root ("/", "/tmp/..", etc.), relative paths,
	// or control chars must be rejected before joining object-store-cache.
	for _, badStage := range []string{"/", "/tmp/..", "///", "/.", "/..", "/a/b/../..", " /tmp/.. ", "relative/stage", "../escape", "/tmp/bad\nstage", "/tmp/bad\x00stage"} {
		derivedRoot := wire.ObjectStoreCacheRootFromStageDir(badStage)
		if derivedRoot == filepath.Join(string(filepath.Separator), wire.ObjectStoreCacheSubdir) {
			t.Fatalf("stageDir=%q unexpectedly joined to %q", badStage, derivedRoot)
		}
		if got, err := artifact.DeriveObjectStoreCachePath(wire.Options{ObjectStoreCacheRoot: derivedRoot}, "main", "sample"); err == nil {
			t.Fatalf("expected invalid stageDir %q (root=%q) to fail, got %q", badStage, derivedRoot, got)
		}
	}

	// Misconfigured direct ObjectStoreCacheRoot values (relative, cleaned-to-root, control chars) are rejected.
	for _, badRoot := range []string{"relative/cache", "../escape", "/", "/tmp/..", "/a/b/../..", "/tmp/bad\nroot", "/tmp/bad\x00root"} {
		if got, err := artifact.DeriveObjectStoreCachePath(wire.Options{ObjectStoreCacheRoot: badRoot}, "main", "s1"); err == nil {
			t.Fatalf("expected invalid ObjectStoreCacheRoot %q to fail, got %q", badRoot, got)
		}
	}

	// Direct empty wire.Options{} fallback validates software.StagingDirectory() as well.
	stageDir := filepath.Join(t.TempDir(), "stage-fallback")
	software.SetStagingDirectory(stageDir)
	gotFallback, err := artifact.DeriveObjectStoreCachePath(wire.Options{}, "env-prod", "store999")
	if err != nil {
		t.Fatalf("derive staging fallback: %v", err)
	}
	wantFallback := filepath.Join(stageDir, wire.ObjectStoreCacheSubdir, "env-prod", "store999")
	if gotFallback != wantFallback {
		t.Fatalf("fallback derived=%q, want %q", gotFallback, wantFallback)
	}
	software.SetStagingDirectory("/tmp/..")
	if got, err := artifact.DeriveObjectStoreCachePath(wire.Options{}, "env-prod", "store999"); err == nil {
		t.Fatalf("expected fallback staging dir /tmp/.. to fail, got %q", got)
	}
}

func TestObjectStoreCachePathCreateEditLegacyAndMultiDataDirPostgres(t *testing.T) {
	db := isolatedDB(t)
	if _, err := db.Exec(artifact.RulesSchema + artifact.RepositorySchema + artifact.UnifiedArtifactRulesSchema + store.EnvTableRenamesDDL); err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	credKey := strings.Repeat("3b", 32)
	instARoot := filepath.Join(t.TempDir(), "instance-a-stage", wire.ObjectStoreCacheSubdir)
	instBRoot := filepath.Join(t.TempDir(), "instance-b-stage", wire.ObjectStoreCacheSubdir)

	muxA := http.NewServeMux()
	registerArtifactMux(muxA, db, wire.Options{
		ProjectID:            "main",
		CredentialKey:        credKey,
		ObjectStoreCacheRoot: instARoot,
	})
	muxB := http.NewServeMux()
	registerArtifactMux(muxB, db, wire.Options{
		ProjectID:            "staging",
		CredentialKey:        credKey,
		ObjectStoreCacheRoot: instBRoot,
	})

	call := func(mux *http.ServeMux, path string, in any) wire.Object {
		t.Helper()
		raw, _ := json.Marshal(in)
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(raw)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("userid", "tester")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("POST %s: HTTP %d: %s", path, w.Code, w.Body.String())
		}
		var out wire.Object
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		return out
	}

	// 1. Create without cachePath derives under Instance A's data directory (never /srv/salt/image/)
	//    and does not eagerly create or mutate filesystem directories.
	createdA := call(muxA, wire.FoundationAPI+"obsconfig/save", wire.Object{
		"name":            "实例A存储",
		"host":            upstream.URL,
		"accessKeyId":     "ak-a",
		"secretAccesskey": "sk-a",
	})
	if createdA["code"] != "200" {
		t.Fatalf("save on instA failed: %#v", createdA)
	}
	dataA := createdA["data"].(map[string]any)
	idA := dataA["id"].(string)
	cacheA := dataA["cachePath"].(string)
	wantCacheA := filepath.Join(instARoot, "main", idA)
	if cacheA != wantCacheA {
		t.Fatalf("instA cachePath=%q, want %q", cacheA, wantCacheA)
	}
	if _, err := os.Stat(cacheA); !os.IsNotExist(err) {
		t.Fatalf("expected save not to create directory on disk, stat err=%v", err)
	}

	// 2. Reject any caller-supplied cache directory on save (arbitrary path, legacy path, traversal, cross-instance, alias, non-string).
	for _, bad := range []wire.Object{
		{"name": "手填任意目录", "host": upstream.URL, "accessKeyId": "ak", "secretAccesskey": "sk", "cachePath": "/tmp/arbitrary"},
		{"name": "手填旧默认路径", "host": upstream.URL, "accessKeyId": "ak", "secretAccesskey": "sk", "cachePath": "/srv/salt/image/"},
		{"name": "手填相对穿越", "host": upstream.URL, "accessKeyId": "ak", "secretAccesskey": "sk", "cachePath": "../../etc/hiops"},
		{"name": "手填跨实例目录", "host": upstream.URL, "accessKeyId": "ak", "secretAccesskey": "sk", "cachePath": filepath.Join(instBRoot, "staging", "x")},
		{"name": "手填别名cacheDir", "host": upstream.URL, "accessKeyId": "ak", "secretAccesskey": "sk", "cacheDir": "/tmp/alias"},
		{"name": "手填别名cache_path", "host": upstream.URL, "accessKeyId": "ak", "secretAccesskey": "sk", "cache_path": "/tmp/snake"},
		{"name": "手填非字符串缓存", "host": upstream.URL, "accessKeyId": "ak", "secretAccesskey": "sk", "cachePath": 12345},
	} {
		resp := call(muxA, wire.FoundationAPI+"obsconfig/save", bad)
		if resp["code"] != "201" {
			t.Fatalf("expected caller-supplied cachePath to return business code 201 (HTTP 200): input=%#v resp=%#v", bad, resp)
		}
	}

	// 3. Create on Instance B (different data dir & env) derives isolated path under instBRoot.
	createdB := call(muxB, wire.FoundationAPI+"obsconfig/save", wire.Object{
		"name":            "实例B存储",
		"host":            upstream.URL,
		"accessKeyId":     "ak-b",
		"secretAccesskey": "sk-b",
	})
	if createdB["code"] != "200" {
		t.Fatalf("save on instB failed: %#v", createdB)
	}
	dataB := createdB["data"].(map[string]any)
	idB := dataB["id"].(string)
	wantCacheB := filepath.Join(instBRoot, "staging", idB)
	if dataB["cachePath"] != wantCacheB {
		t.Fatalf("instB cachePath=%q, want %q", dataB["cachePath"], wantCacheB)
	}

	// 4. Edit existing store: omitting cachePath OR echoing unchanged cachePath succeeds and preserves path;
	//    attempting to modify cachePath is rejected without changing DB.
	editOmit := call(muxA, wire.FoundationAPI+"obsconfig/update", wire.Object{
		"id":              idA,
		"name":            "实例A存储已改名",
		"host":            upstream.URL,
		"accessKeyId":     wire.MaskedStorageKey,
		"secretAccesskey": wire.MaskedStorageKey,
	})
	if editOmit["code"] != "200" || editOmit["data"].(map[string]any)["cachePath"] != wantCacheA {
		t.Fatalf("update omitting cachePath failed or altered cachePath: %#v", editOmit)
	}
	editEcho := call(muxA, wire.FoundationAPI+"obsconfig/update", wire.Object{
		"id":              idA,
		"name":            "实例A存储回传原路径",
		"host":            upstream.URL,
		"cachePath":       wantCacheA,
		"accessKeyId":     "",
		"secretAccesskey": "",
	})
	if editEcho["code"] != "200" || editEcho["data"].(map[string]any)["cachePath"] != wantCacheA {
		t.Fatalf("update echoing unchanged cachePath failed: %#v", editEcho)
	}
	editTamper := call(muxA, wire.FoundationAPI+"obsconfig/update", wire.Object{
		"id":              idA,
		"name":            "实例A存储试图改目录",
		"host":            upstream.URL,
		"cachePath":       "/tmp/tampered-cache",
		"accessKeyId":     wire.MaskedStorageKey,
		"secretAccesskey": wire.MaskedStorageKey,
	})
	if editTamper["code"] != "201" {
		t.Fatalf("expected update tampering cachePath to return business code 201 (HTTP 200): %#v", editTamper)
	}
	loadedA, err := artifact.LoadRepository(t.Context(), db, credKey, idA)
	if err != nil || loadedA.Cache != wantCacheA {
		t.Fatalf("expected persisted cachePath %q unchanged after rejected edit, got %q err=%v", wantCacheA, loadedA.Cache, err)
	}

	// 5. Legacy registrations:
	//    (a) legacy custom path with real file on disk -> preserved across query/update/delete, file untouched!
	//    (b) legacy /srv/salt/image/ -> preserved across query/update without moving or rewriting!
	//    (c) legacy empty cache_path '' -> backfilled with derived path on update (still rejects manual input)!
	legacyDiskDir := filepath.Join(t.TempDir(), "legacy-store-files")
	if err := os.MkdirAll(legacyDiskDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sentinelFile := filepath.Join(legacyDiskDir, "existing-artifact.bin")
	if err := os.WriteFile(sentinelFile, []byte("keep-untouched"), 0o600); err != nil {
		t.Fatal(err)
	}

	sealLegacy := func(id string) ([]byte, []byte) {
		ak, err := keyring.SealCredential(credKey, id+"/accessKeyId", "legacy-ak")
		if err != nil {
			t.Fatal(err)
		}
		sk, err := keyring.SealCredential(credKey, id+"/secretAccesskey", "legacy-sk")
		if err != nil {
			t.Fatal(err)
		}
		return ak, sk
	}
	ak1, sk1 := sealLegacy("legacy-disk-1")
	ak2, sk2 := sealLegacy("legacy-salt-2")
	ak3, sk3 := sealLegacy("legacy-empty-3")
	if _, err := db.Exec(`INSERT INTO delivery_object_stores(id,name,host,access_keyid,secret_accesskey,cache_path,created_by) VALUES
		('legacy-disk-1','旧盘存储',$1,$2,$3,$4,'legacy'),
		('legacy-salt-2','旧默认存储',$1,$5,$6,'/srv/salt/image/','legacy'),
		('legacy-empty-3','旧空路径存储',$1,$7,$8,'','legacy')`,
		upstream.URL, ak1, sk1, legacyDiskDir, ak2, sk2, ak3, sk3); err != nil {
		t.Fatalf("seed legacy object stores: %v", err)
	}

	// (a) Update legacy-disk-1 omitting cachePath -> preserves legacyDiskDir and keeps sentinel file intact.
	updLegacy1 := call(muxA, wire.FoundationAPI+"obsconfig/update", wire.Object{
		"id":              "legacy-disk-1",
		"name":            "旧盘存储已编辑",
		"host":            upstream.URL,
		"accessKeyId":     wire.MaskedStorageKey,
		"secretAccesskey": wire.MaskedStorageKey,
	})
	if updLegacy1["code"] != "200" || updLegacy1["data"].(map[string]any)["cachePath"] != legacyDiskDir {
		t.Fatalf("legacy-disk-1 update failed or altered cachePath: %#v", updLegacy1)
	}
	// Attempting to change legacy-disk-1 cachePath must be rejected.
	if badUpd := call(muxA, wire.FoundationAPI+"obsconfig/update", wire.Object{
		"id":              "legacy-disk-1",
		"name":            "旧盘存储改路径",
		"host":            upstream.URL,
		"cachePath":       filepath.Join(instARoot, "main", "legacy-disk-1"),
		"accessKeyId":     wire.MaskedStorageKey,
		"secretAccesskey": wire.MaskedStorageKey,
	}); badUpd["code"] != "201" {
		t.Fatalf("expected changing legacy cachePath to return business code 201 (HTTP 200): %#v", badUpd)
	}

	// (b) Update legacy-salt-2 echoing /srv/salt/image/ -> preserves /srv/salt/image/.
	updLegacy2 := call(muxA, wire.FoundationAPI+"obsconfig/update", wire.Object{
		"id":              "legacy-salt-2",
		"name":            "旧默认存储已编辑",
		"host":            upstream.URL,
		"cachePath":       "/srv/salt/image/",
		"accessKeyId":     wire.MaskedStorageKey,
		"secretAccesskey": wire.MaskedStorageKey,
	})
	if updLegacy2["code"] != "200" || updLegacy2["data"].(map[string]any)["cachePath"] != "/srv/salt/image/" {
		t.Fatalf("legacy-salt-2 update failed or altered legacy path: %#v", updLegacy2)
	}

	// (c) legacy-empty-3 rejects manual cachePath on update, and derives platform path when omitted.
	if badEmpty := call(muxA, wire.FoundationAPI+"obsconfig/update", wire.Object{
		"id":              "legacy-empty-3",
		"name":            "旧空路径手填",
		"host":            upstream.URL,
		"cachePath":       "/tmp/manual-fill",
		"accessKeyId":     wire.MaskedStorageKey,
		"secretAccesskey": wire.MaskedStorageKey,
	}); badEmpty["code"] != "201" {
		t.Fatalf("expected manual cachePath on empty legacy row to return business code 201 (HTTP 200): %#v", badEmpty)
	}
	updLegacy3 := call(muxA, wire.FoundationAPI+"obsconfig/update", wire.Object{
		"id":              "legacy-empty-3",
		"name":            "旧空路径自动补全",
		"host":            upstream.URL,
		"accessKeyId":     wire.MaskedStorageKey,
		"secretAccesskey": wire.MaskedStorageKey,
	})
	wantLegacy3 := filepath.Join(instARoot, "main", "legacy-empty-3")
	if updLegacy3["code"] != "200" || updLegacy3["data"].(map[string]any)["cachePath"] != wantLegacy3 {
		t.Fatalf("legacy-empty-3 update should derive %q, got %#v", wantLegacy3, updLegacy3)
	}

	// Delete legacy-disk-1 DB record -> sentinel file on disk must remain untouched (no move/cleanup).
	delLegacy1 := call(muxA, wire.FoundationAPI+"obsconfig/delete", wire.Object{"id": "legacy-disk-1"})
	if delLegacy1["code"] != "200" {
		t.Fatalf("delete legacy-disk-1 failed: %#v", delLegacy1)
	}
	gotSentinel, err := os.ReadFile(sentinelFile)
	if err != nil || string(gotSentinel) != "keep-untouched" {
		t.Fatalf("expected existing file %s to remain untouched, got %q err=%v", sentinelFile, string(gotSentinel), err)
	}

	// Verify misconfigured relative and cleaned-to-root cache roots reject new registrations (HTTP 200, code 201, zero rows).
	for _, tc := range []struct {
		label string
		root  string
	}{
		{"相对根目录测试", "relative/not-abs"},
		{"系统根目录测试", wire.ObjectStoreCacheRootFromStageDir("/")},
		{"清理后根目录测试", wire.ObjectStoreCacheRootFromStageDir("/tmp/..")},
	} {
		muxBad := http.NewServeMux()
		registerArtifactMux(muxBad, db, wire.Options{
			ProjectID:            "main",
			CredentialKey:        credKey,
			ObjectStoreCacheRoot: tc.root,
		})
		if badSave := call(muxBad, wire.FoundationAPI+"obsconfig/save", wire.Object{
			"name":            tc.label,
			"host":            upstream.URL,
			"accessKeyId":     "ak",
			"secretAccesskey": "sk",
		}); badSave["code"] != "201" {
			t.Fatalf("expected %s (root=%q) to return business code 201 (HTTP 200): %#v", tc.label, tc.root, badSave)
		}
		var cnt int
		if err := db.QueryRow("SELECT COUNT(*) FROM delivery_object_stores WHERE name=$1", tc.label).Scan(&cnt); err != nil || cnt != 0 {
			t.Fatalf("expected zero rows for rejected %s, got count=%d err=%v", tc.label, cnt, err)
		}
	}
}
