package app

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/configcenter"

	"hiops/internal/delivery/wire"

	"hiops/internal/delivery/engineering"
	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
	"hiops/internal/keyring"
)

func TestConfigEnvironmentWorkKeysPostgres(t *testing.T) {
	const installedKey, keyA, keyB = "only-installed-1", "fixture-a-work01", "fixture-b-work02"
	const mainValue, outValue = "synthetic-main-value", "synthetic-updated-value"
	ctx := t.Context()
	boot, h := projectionServer(t, Options{
		ConfigCenter: configcenter.Options{WorkKey: installedKey},
		Delivery:     wire.Options{CredentialKey: strings.Repeat("71", 32)},
	})
	admin := loginProjectionUser(t, h, "admin")
	post := func(handler http.Handler, path string, body any, status int) httpx.PortalInput {
		t.Helper()
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(data)).WithContext(ctx)
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(admin)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		var out httpx.PortalInput
		if err := json.Unmarshal(w.Body.Bytes(), &out); w.Code != status || err != nil {
			t.Fatalf("%s returned HTTP %d, expected %d: %v", path, w.Code, status, err)
		}
		return out
	}
	makeLabel := func(handler http.Handler, label, value string, allowed bool) {
		t.Helper()
		out := post(handler, configcenter.ManagerPrefix+"/addLabelConfig", httpx.PortalInput{
			"labelName": label, "attribute": "fixture", "configs": []httpx.PortalInput{
				{"name": "Fixture Secret", "key": "fixtureSecret", "type": "pwd", "value": value},
			},
		}, 200)
		if (out["code"] == "200") != allowed {
			t.Fatalf("unexpected code for selected fixture environment: %v", out["code"])
		}
	}
	readLabel := func(handler http.Handler, label, expected string, readable bool) {
		t.Helper()
		out := post(handler, configcenter.ManagerPrefix+"/queryConfigs", httpx.PortalInput{
			"operationType": "all", "labelName": label, "filterByAppid": true,
		}, 200)
		if out["code"] != "200" {
			t.Fatalf("original read returned %v", out["code"])
		}
		labels := out["data"].([]any)
		if len(labels) != 1 {
			t.Fatalf("expected one local fixture label, got %d", len(labels))
		}
		rows := labels[0].(map[string]any)["configs"].([]any)
		value, found := rows[0].(map[string]any)["value"]
		if found != readable || readable && value != expected {
			t.Fatal("selected environment returned an unreadable or unexpected fixture value")
		}
	}
	selectEnv := func(handler http.Handler, id string) {
		t.Helper()
		post(handler, testNativeAPI+"/session/environment", httpx.PortalInput{"environmentId": id}, 200)
	}
	ciphertext := func(db *sql.DB, label string) (string, string) {
		t.Helper()
		var id, sealed string
		err := db.QueryRowContext(ctx, `SELECT p.id,p.payload->>'value'
 FROM config_items p JOIN config_labels l ON l.id=p.payload->>'confId'
 WHERE l.payload->>'labelName'=$1`, label).Scan(&id, &sealed)
		if err != nil || !strings.HasPrefix(sealed, keyring.AESValuePrefix) {
			t.Fatalf("expected a persisted ciphertext: %v", err)
		}
		return id, sealed
	}

	// First exercise the legacy installation with only the historical setting.
	selectEnv(h, "main")
	makeLabel(h, "InstalledFixture", mainValue, true)
	readLabel(h, "InstalledFixture", mainValue, true)
	_, installedCipher := ciphertext(mainEnvDB(t, boot), "InstalledFixture")
	if v, err := keyring.DecryptValue(installedCipher, []byte(installedKey)); err != nil || v != mainValue {
		t.Fatal("legacy installation key could not read the original ciphertext")
	}
	alpha := createProjectionEnvironment(t, h, admin, "Alpha Key Fixture")
	beta := createProjectionEnvironment(t, h, admin, "Beta Key Fixture")
	absent := createProjectionEnvironment(t, h, admin, "No Key Fixture")
	opts := boot.options
	raw, err := json.Marshal(map[string]string{alpha: keyA, beta: keyB})
	if err != nil {
		t.Fatal(err)
	}
	if err := opts.ConfigureConfigEnvironmentWorkKeys(string(raw)); err != nil {
		t.Fatal(err)
	}
	api, err := New(ctx, boot.DB, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeProjectionScopes(api) })
	h = historicalHandler(t, api, nil)

	const label = "ScopedFixture"
	seen := make([]string, 0, 2)
	jobs := make(map[string]string, 2)
	const logs = contract.DeployPrefix + "/queryLogs"
	for _, tc := range []struct{ env, own, other string }{{alpha, keyA, keyB}, {beta, keyB, keyA}} {
		selectEnv(h, tc.env)
		makeLabel(h, label, "synthetic-initial-value", true)
		readLabel(h, label, "synthetic-initial-value", true)
		scope, err := api.legacyEnvironment(ctx, tc.env)
		if err != nil {
			t.Fatal(err)
		}
		if len(scope.server.options.ConfigEnvironmentWorkKeys) != 0 {
			t.Fatal("child inherited the installation's key map")
		}
		pid, _ := ciphertext(scope.db, label)
		definition := post(h, contract.Prefix+"/save", httpx.PortalInput{"amName": "Configuration fixture", "amVersion": "1", "amType": "app", "share": "N",
			"steps": []httpx.PortalInput{{"stepType": "updateConfig", "stepName": "Update fixture password", "configs": []httpx.PortalInput{
				{"pid": pid, "key": "fixtureSecret", "name": "Fixture Secret", "type": "string", "value": outValue},
			}}}}, 200)
		template := httpx.PortalText(definition, "data")
		if definition["code"] != "200" || template == "" {
			t.Fatalf("original model save returned %v", definition["code"])
		}
		run := post(h, contract.DeployPrefix+"/deployApp", httpx.PortalInput{"amId": template, "jobName": "Environment key fixture", "timeOut": 120, "regions": "default"}, 200)
		job := httpx.PortalText(run, "jobId")
		if run["code"] != "200" || job == "" {
			t.Fatalf("original model deploy returned %v", run["code"])
		}
		jobs[tc.env] = job

		// Reopen the same configuration as a separate worker would at startup.
		worker, err := New(ctx, boot.DB, opts)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { closeProjectionScopes(worker) })
		workerScope, err := worker.legacyEnvironment(ctx, tc.env)
		if err != nil {
			t.Fatal(err)
		}
		for range 3 {
			if err := workerScope.server.ReconcileLegacyAppDeploy(ctx); err != nil {
				t.Fatal(err)
			}
		}
		readLabel(h, label, outValue, true)
		receipt := post(h, logs, httpx.PortalInput{"jobId": job, "pageNum": 1, "pageSize": 10}, 200)
		entries, _ := receipt["data"].([]any)
		receiptText := engineering.Marshal(entries)
		if receipt["code"] != "200" || len(entries) != 1 || !strings.Contains(receiptText, `"logType":"updateConfig"`) ||
			!strings.Contains(receiptText, `"status":"success"`) || strings.Contains(receiptText, outValue) {
			t.Fatal("authorized application did not get its own sanitized update receipt")
		}
		_, sealed := ciphertext(scope.db, label)
		if v, err := keyring.DecryptValue(sealed, []byte(tc.own)); err != nil || v != outValue {
			t.Fatal("selected environment's key could not decrypt its own update")
		}
		for _, wrong := range []string{tc.other, installedKey} {
			if _, err := keyring.DecryptValue(sealed, []byte(wrong)); err == nil {
				t.Fatal("fixture ciphertext was readable with an unrelated environment key")
			}
		}
		seen = append(seen, sealed)
	}
	if seen[0] == seen[1] {
		t.Fatal("separate environments shared a sealed configuration")
	}
	for _, pair := range [][2]string{{alpha, beta}, {beta, alpha}} {
		selectEnv(h, pair[0])
		receipt := post(h, logs, httpx.PortalInput{"jobId": jobs[pair[1]], "pageNum": 1, "pageSize": 10}, 200)
		entries, _ := receipt["data"].([]any)
		if receipt["code"] != "200" || len(entries) != 0 || strings.Contains(engineering.Marshal(receipt), jobs[pair[1]]) {
			t.Fatal("selected environment exposed another environment's update receipt")
		}
	}
	// Install a legacy ciphertext from another environment in an unregistered
	// schema. It must remain unreadable and the old key cannot save new values.
	selectEnv(h, absent)
	makeLabel(h, label, "must-not-be-written", false)
	missing, err := api.legacyEnvironment(ctx, absent)
	if err != nil {
		t.Fatal(err)
	}
	if missing.server.options.ConfigCenter.WorkKey != "" {
		t.Fatal("unregistered environment inherited a configuration work key")
	}
	for _, row := range []struct {
		table, id string
		data      httpx.PortalInput
	}{
		{"config_labels", "unregistered-label", httpx.PortalInput{"confId": "unregistered-label", "labelName": label, "appId": absent}},
		{"config_items", "unregistered-value", httpx.PortalInput{"paramsId": "unregistered-value", "confId": "unregistered-label",
			"key": "fixtureSecret", "name": "Fixture Secret", "type": "pwd", "value": installedCipher}},
	} {
		if _, err := missing.db.ExecContext(ctx, "INSERT INTO "+row.table+"(id,payload) VALUES($1,$2)", row.id, engineering.Marshal(row.data)); err != nil {
			t.Fatal(err)
		}
	}
	readLabel(h, label, "", false)
	selectEnv(h, "main")
	readLabel(h, "InstalledFixture", mainValue, true)
}
