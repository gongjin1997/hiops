package previous_test

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/audit"
	"hiops/internal/keyring"
	"hiops/internal/migrate/previous"
)

type mockSaltNodeEntry struct {
	kind    string
	mode    string
	user    string
	group   string
	content []byte
}

func startMockSaltMasterForUpgrade(t *testing.T, minionID, username, password string, initial map[string]*mockSaltNodeEntry) (*httptest.Server, *sync.Mutex, map[string]*mockSaltNodeEntry) {
	t.Helper()
	var mu sync.Mutex
	entries := map[string]*mockSaltNodeEntry{
		"/opt/hiops/files": {kind: "dir", mode: "0755", user: "root", group: "root"},
		"/liveops/files":   {kind: "dir", mode: "0755", user: "root", group: "root"},
	}
	for k, v := range initial {
		entries[k] = v
	}
	listDir := func(dir string) []string {
		out := []string{".", ".."}
		prefix := dir + "/"
		var names []string
		for k := range entries {
			if !strings.HasPrefix(k, prefix) {
				continue
			}
			rest := strings.TrimPrefix(k, prefix)
			if rest != "" && !strings.Contains(rest, "/") {
				names = append(names, rest)
			}
		}
		sort.Strings(names)
		return append(out, names...)
	}
	hashHex := func(b []byte) string {
		s := sha256.Sum256(b)
		return hex.EncodeToString(s[:])
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/login" {
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["username"] != username || body["password"] != password {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"return": []any{map[string]any{
				"token": "upgrade-salt-token", "expire": time.Now().Add(time.Minute).Unix(),
			}}})
			return
		}
		if r.URL.Path != "/" || r.Header.Get("X-Auth-Token") != "upgrade-salt-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var calls []struct {
			Function string         `json:"fun"`
			Args     []string       `json:"arg"`
			Kwargs   map[string]any `json:"kwarg"`
		}
		if err := json.NewDecoder(r.Body).Decode(&calls); err != nil || len(calls) != 1 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		c := calls[0]
		var ans any
		switch c.Function {
		case "file.stats":
			p := c.Args[0]
			e, ok := entries[p]
			if !ok {
				ans = "ERROR: Path not found: " + p
			} else {
				st := map[string]any{"type": e.kind, "target": p, "mode": e.mode, "user": e.user, "group": e.group, "size": len(e.content)}
				if c.Kwargs["hash_type"] == "sha256" && e.kind == "file" {
					st["sum"] = hashHex(e.content)
				}
				ans = st
			}
		case "file.readdir":
			p := c.Args[0]
			if e, ok := entries[p]; ok && e.kind == "dir" {
				ans = listDir(p)
			} else {
				ans = "ERROR: not dir"
			}
		case "file.is_hardlink":
			ans = false
		case "file.mkdir":
			p := c.Args[0]
			mode := "0755"
			if m, ok := c.Kwargs["mode"].(string); ok && m != "" {
				mode = m
			}
			entries[p] = &mockSaltNodeEntry{kind: "dir", mode: mode, user: "root", group: "root"}
			ans = nil
		case "file.copy":
			se, ok := entries[c.Args[0]]
			if !ok || se.kind != "file" {
				ans = false
			} else {
				entries[c.Args[1]] = &mockSaltNodeEntry{
					kind: "file", mode: "0600", user: "root", group: "root",
					content: append([]byte(nil), se.content...),
				}
				ans = true
			}
		case "file.chown":
			if e, ok := entries[c.Args[0]]; ok {
				e.user, e.group = c.Args[1], c.Args[2]
			}
			ans = nil
		case "file.set_mode":
			if e, ok := entries[c.Args[0]]; ok {
				e.mode = c.Args[1]
			}
			ans = c.Args[1]
		case "file.remove":
			delete(entries, c.Args[0])
			ans = true
		default:
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"return": []any{map[string]any{minionID: ans}}})
	}))
	t.Cleanup(srv.Close)
	return srv, &mu, entries
}

func TestUpgradeSaltManagedFilesRelocationAndLeftoverPostgres(t *testing.T) {
	ctx := t.Context()
	db, _ := createIsolatedDatabase(t, "hiops_salt_mig")
	loadSanitizedBaselineSQL(t, db)

	var key [32]byte
	rand.Read(key[:])
	credKey := hex.EncodeToString(key[:])
	saltPass := rand.Text()
	const (
		minionID   = "p802-upgrade-minion-01"
		saltUser   = "saltproof"
		assetID    = "p802-salt-asset-01"
		oldOK      = "/liveops/files/p802/app.conf"
		newOK      = "/opt/hiops/files/p802/app.conf"
		oldMiss    = "/liveops/files/p802/missing.conf"
		newMiss    = "/opt/hiops/files/p802/missing.conf"
		oldCustom  = "/etc/legacy-custom/ext.conf"
		newCustom  = "/opt/hiops/files/etc/legacy-custom/ext.conf"
		oldDrifted = "/liveops/files/p802/drifted.conf"
		newDrifted = "/opt/hiops/files/p802/drifted.conf"
		oldGrant   = "/liveops/files/p802/old-grant.conf"
		oldMaster  = "/liveops/files/p802/old-master.conf"
		oldResumed = "/liveops/files/p802/resumed.conf"
		newResumed = "/opt/hiops/files/p802/resumed.conf"
	)
	body := []byte("[p802]\nenv=main\nmanaged=true\n")
	sum := sha256.Sum256(body)
	digest := hex.EncodeToString(sum[:])
	driftedBody := []byte("[p802]\nenv=main\nmanaged=DRIFTED_ON_DISK\n")

	srv, mu, entries := startMockSaltMasterForUpgrade(t, minionID, saltUser, saltPass, map[string]*mockSaltNodeEntry{
		path.Dir(oldOK):      {kind: "dir", mode: "0755", user: "root", group: "root"},
		path.Dir(newResumed): {kind: "dir", mode: "0755", user: "root", group: "root"},
		oldGrant:             {kind: "file", mode: "0640", user: "appuser", group: "appgroup", content: body},
		oldMaster:            {kind: "file", mode: "0640", user: "appuser", group: "appgroup", content: body},
		oldOK:                {kind: "file", mode: "0640", user: "appuser", group: "appgroup", content: body},
		oldDrifted:           {kind: "file", mode: "0640", user: "appuser", group: "appgroup", content: driftedBody},
		newResumed:           {kind: "file", mode: "0640", user: "appuser", group: "appgroup", content: body},
	})

	// Seed pre-upgrade legacy Salt master, CMDB host, minion binding, and file rules in public schema (main).
	var masterID int64 = 101
	sealed, err := keyring.SealCredential(credKey, keyring.SaltMasterOwner("main", masterID, "127.0.0.1", false), saltPass)
	if err != nil {
		t.Fatalf("seal legacy master secret: %v", err)
	}
	seedStmts := []struct {
		query string
		args  []any
	}{
		{
			`INSERT INTO public.liveops_master_configs(id, endpoint, address, username, secret, state, running, revision, properties, creator, updater)
OVERRIDING SYSTEM VALUE
VALUES ($1, $2, '127.0.0.1'::inet, $3, $4, 'ok', 'ok', 1, '{"authmodule":"pam"}'::jsonb, 'sample_admin', 'sample_admin')`,
			[]any{masterID, srv.URL, saltUser, sealed},
		},
		{
			`SELECT setval(pg_get_serial_sequence('public.liveops_master_configs','id'), GREATEST($1::bigint, 101), true)`,
			[]any{masterID},
		},
		{
			`INSERT INTO public.legacy_cmdb_documents(kind, id, payload)
VALUES ('cmdb_host_t', $1, jsonb_build_object('id',$1::text,'appid','main','host_name','p802-salt-host-01','host_innerip','192.0.2.88','pip',$2::text))`,
			[]any{assetID, masterID},
		},
		{
			`INSERT INTO public.liveops_salt_minion_bindings(app_id, asset_id, host_name, host_ip, master_id, minion_id, actor)
VALUES ('main', $1, 'p802-salt-host-01', '192.0.2.88', $2, $3, 'sample_admin')`,
			[]any{assetID, masterID, minionID},
		},
		{
			`INSERT INTO public.liveops_salt_file_rules(app_id, asset_id, source, destination, sha256, grant_id, master_revision, actor)
 SELECT 'main', $1, 'salt://file/p802/old-grant.conf', $2, $4, gen_random_uuid(), 1, 'sample_admin'
 UNION ALL
 SELECT 'main', $1, 'salt://file/p802/old-master.conf', $3, $4, grant_id, 2, 'sample_admin'
 FROM public.liveops_salt_minion_bindings WHERE app_id='main' AND asset_id=$1`,
			[]any{assetID, oldGrant, oldMaster, digest},
		},
		{
			`INSERT INTO public.liveops_salt_file_rules(app_id, asset_id, source, destination, sha256, grant_id, master_revision, actor)
SELECT 'main', $1, 'salt://file/p802/app.conf', $2, $3, grant_id, 1, 'sample_admin'
FROM public.liveops_salt_minion_bindings WHERE app_id='main' AND asset_id=$1`,
			[]any{assetID, oldOK, digest},
		},
		{
			`INSERT INTO public.liveops_salt_file_rules(app_id, asset_id, source, destination, sha256, grant_id, master_revision, actor)
SELECT 'main', $1, 'salt://file/p802/missing.conf', $2, $3, grant_id, 1, 'sample_admin'
FROM public.liveops_salt_minion_bindings WHERE app_id='main' AND asset_id=$1`,
			[]any{assetID, oldMiss, digest},
		},
		{
			`INSERT INTO public.liveops_salt_file_rules(app_id, asset_id, source, destination, sha256, grant_id, master_revision, actor)
SELECT 'main', $1, 'salt://file/p802/ext.conf', $2, $3, grant_id, 1, 'sample_admin'
FROM public.liveops_salt_minion_bindings WHERE app_id='main' AND asset_id=$1`,
			[]any{assetID, oldCustom, digest},
		},
		{
			`INSERT INTO public.liveops_salt_file_rules(app_id, asset_id, source, destination, sha256, grant_id, master_revision, actor)
SELECT 'main', $1, 'salt://file/p802/drifted.conf', $2, $3, grant_id, 1, 'sample_admin'
FROM public.liveops_salt_minion_bindings WHERE app_id='main' AND asset_id=$1`,
			[]any{assetID, oldDrifted, digest},
		},
		{
			`INSERT INTO public.liveops_salt_file_rules(app_id, asset_id, source, destination, sha256, grant_id, master_revision, actor)
SELECT 'main', $1, 'salt://file/p802/resumed.conf', $2, $3, grant_id, 1, 'sample_admin'
FROM public.liveops_salt_minion_bindings WHERE app_id='main' AND asset_id=$1`,
			[]any{assetID, oldResumed, digest},
		},
	}
	for i, st := range seedStmts {
		if _, err := db.ExecContext(ctx, st.query, st.args...); err != nil {
			t.Fatalf("seed pre-upgrade salt row %d: %v", i, err)
		}
	}

	auditSigner, err := audit.ParseAuditSigner(strings.Repeat("3c", 32), false, "")
	if err != nil {
		t.Fatal(err)
	}
	audit.SetActiveAuditSigner(auditSigner)
	t.Cleanup(func() { audit.SetActiveAuditSigner(nil) })

	rep, err := previous.Run(ctx, db, previous.Options{
		BackupDir:      t.TempDir(),
		InstalledEnv:   "main",
		InstalledAppID: "hiops",
		CredentialKey:  credKey,
		SaltHTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("previous.Run failed: %v", err)
	}
	if !rep.Verification.Passed {
		t.Fatalf("verification failed: %+v", rep.Verification)
	}
	if rep.SaltFileRulesRewritten != 7 || rep.SaltFilesMoved != 2 || rep.SaltFilesMoveFailed != 5 {
		t.Fatalf("unexpected salt file migration counts: rewritten=%d moved=%d failed=%d",
			rep.SaltFileRulesRewritten, rep.SaltFilesMoved, rep.SaltFilesMoveFailed)
	}

	// Ensure report error strings are sanitized (never leak raw pq/HTTP/URL strings).
	for _, mv := range rep.SaltFileMoves {
		if strings.Contains(mv.Error, "pq:") || strings.Contains(mv.Error, "https://") || strings.Contains(mv.Error, "127.0.0.1") {
			t.Fatalf("raw internal error leaked into report: %+v", mv)
		}
	}

	// Verify DB rule destinations in main's upgraded env_* schema (no /opt/hiops/files/liveops/files/... bug!).
	var mainNS string
	if err := db.QueryRowContext(ctx, `SELECT namespace FROM env_storages WHERE environment_id='main'`).Scan(&mainNS); err != nil {
		t.Fatalf("lookup main env schema: %v", err)
	}
	rows, err := db.QueryContext(ctx, `SELECT source, destination FROM `+mainNS+`.node_salt_file_rules WHERE app_id='main' AND asset_id=$1 ORDER BY source`, assetID)
	if err != nil {
		t.Fatalf("query migrated rules: %v", err)
	}
	gotDest := map[string]string{}
	for rows.Next() {
		var src, dst string
		if err := rows.Scan(&src, &dst); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		gotDest[src] = dst
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		t.Fatal(err)
	}
	rows.Close()
	if gotDest["salt://file/p802/app.conf"] != newOK ||
		gotDest["salt://file/p802/missing.conf"] != newMiss ||
		gotDest["salt://file/p802/ext.conf"] != newCustom ||
		gotDest["salt://file/p802/drifted.conf"] != newDrifted ||
		gotDest["salt://file/p802/resumed.conf"] != newResumed {
		t.Fatalf("unexpected rewritten destinations: %+v", gotDest)
	}

	// Verify the simulated Minion file kept exact SHA-256/mode/owner/group and removed old copy;
	// drifted file preserved original copy untouched and did NOT create destination.
	mu.Lock()
	_, oldStillThere := entries[oldOK]
	movedEntry := entries[newOK]
	driftedOldEntry := entries[oldDrifted]
	_, driftedNewCreated := entries[newDrifted]
	mu.Unlock()
	if oldStillThere {
		t.Fatalf("expected old file %s removed after verified migration", oldOK)
	}
	if movedEntry == nil || movedEntry.mode != "0640" || movedEntry.user != "appuser" || movedEntry.group != "appgroup" {
		t.Fatalf("expected migrated entry with preserved attributes, got %+v", movedEntry)
	}
	if driftedOldEntry == nil || string(driftedOldEntry.content) != string(driftedBody) || driftedNewCreated {
		t.Fatalf("drifted legacy file must remain untouched and not be copied: old=%+v newCreated=%v", driftedOldEntry, driftedNewCreated)
	}

	// Verify leftovers: moved & already_migrated rules must NOT have unresolved salt_file_move_required leftovers;
	// missing, drifted, and non-legacy-root rules MUST have leftovers.
	leftoverKeys := map[string]bool{}
	for _, lo := range rep.Leftovers {
		if lo.Category == "salt_file_move_required" {
			leftoverKeys[lo.ItemKey] = true
		}
	}
	if leftoverKeys["main:"+assetID+":"+oldOK] || leftoverKeys["main:"+assetID+":"+oldResumed] {
		t.Fatalf("successfully migrated/resumed files should not remain in salt_file_move_required leftovers: %+v", leftoverKeys)
	}
	if !leftoverKeys["main:"+assetID+":"+oldMiss] || !leftoverKeys["main:"+assetID+":"+oldCustom] || !leftoverKeys["main:"+assetID+":"+oldDrifted] {
		t.Fatalf("expected failed moves recorded in salt_file_move_required leftovers, got %+v", leftoverKeys)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, stale := range []string{oldGrant, oldMaster} {
		if !leftoverKeys["main:"+assetID+":"+stale] || entries[stale] == nil || entries["/opt/hiops/files/p802/"+path.Base(stale)] != nil {
			t.Fatalf("a stale registration must only create a leftover, without moving %s", stale)
		}
	}

}
