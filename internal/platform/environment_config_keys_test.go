package platform

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"liveops/internal/legacyappmodel"
	"liveops/internal/legacyconfigcenter"
	"liveops/internal/legacydelivery"
	"liveops/internal/legacyobject"
)

func TestConfigEnvironmentWorkKeysPostgres(t *testing.T) {
	const installedKey, keyA, keyB = "only-installed-1", "fixture-a-work01", "fixture-b-work02"
	const mainValue, outValue = "synthetic-main-value", "synthetic-updated-value"
	ctx := t.Context()
	boot, h := projectionServer(t, Options{
		ConfigCenter: legacyconfigcenter.Options{WorkKey: installedKey},
		Delivery:     legacydelivery.Options{CredentialKey: strings.Repeat("71", 32)},
	})
	admin := loginProjectionUser(t, h, "admin")
	post := func(handler http.Handler, path string, body any, status int) portalInput {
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
		var out portalInput
		if err := json.Unmarshal(w.Body.Bytes(), &out); w.Code != status || err != nil {
			t.Fatalf("%s returned HTTP %d, expected %d: %v", path, w.Code, status, err)
		}
		return out
	}
	makeLabel := func(handler http.Handler, label, value string, allowed bool) {
		t.Helper()
		out := post(handler, legacyconfigcenter.ManagerPrefix+"/addLabelConfig", portalInput{
			"labelName": label, "attribute": "fixture", "configs": []portalInput{
				{"name": "Fixture Secret", "key": "fixtureSecret", "type": "pwd", "value": value},
			},
		}, 200)
		if (out["code"] == "200") != allowed {
			t.Fatalf("unexpected code for selected fixture environment: %v", out["code"])
		}
	}
	readLabel := func(handler http.Handler, label, expected string, readable bool) {
		t.Helper()
		out := post(handler, legacyconfigcenter.ManagerPrefix+"/queryConfigs", portalInput{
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
		post(handler, testNativeAPI+"/session/environment", portalInput{"environmentId": id}, 200)
	}
	ciphertext := func(s *Server, label string) (string, string) {
		t.Helper()
		var id, sealed string
		err := s.DB.QueryRowContext(ctx, `SELECT p.id,p.payload->>'value'
 FROM legacy_config_center_docs p JOIN legacy_config_center_docs l ON l.id=p.payload->>'confId'
 WHERE p.kind='ops_configparams_t' AND l.kind='ops_configlabel_t' AND l.payload->>'labelName'=$1`, label).Scan(&id, &sealed)
		if err != nil || !strings.HasPrefix(sealed, legacyobject.AESValuePrefix) {
			t.Fatalf("expected a persisted ciphertext: %v", err)
		}
		return id, sealed
	}

	// First exercise the legacy installation with only the historical setting.
	selectEnv(h, "main")
	makeLabel(h, "InstalledFixture", mainValue, true)
	readLabel(h, "InstalledFixture", mainValue, true)
	_, installedCipher := ciphertext(boot, "InstalledFixture")
	if v, err := legacyobject.DecryptValue(installedCipher, []byte(installedKey)); err != nil || v != mainValue {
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
	h = api.Handler(nil)

	const label = "ScopedFixture"
	seen := make([]string, 0, 2)
	jobs := make(map[string]string, 2)
	const logs = legacyappmodel.DeployPrefix + "/queryLogs"
	for _, tc := range []struct{ env, own, other string }{{alpha, keyA, keyB}, {beta, keyB, keyA}} {
		selectEnv(h, tc.env)
		makeLabel(h, label, "synthetic-initial-value", true)
		readLabel(h, label, "synthetic-initial-value", true)
		scope, err := api.legacyEnvironment(ctx, tc.env)
		if err != nil {
			t.Fatal(err)
		}
		if scope.server.options.ConfigCenter.External != nil || len(scope.server.options.ConfigEnvironmentWorkKeys) != 0 {
			t.Fatal("child inherited the installation's integration or the key map")
		}
		pid, _ := ciphertext(scope.server, label)
		definition := post(h, legacyappmodel.Prefix+"/save", portalInput{"amName": "Configuration fixture", "amVersion": "1", "amType": "app", "share": "N",
			"steps": []portalInput{{"stepType": "updateConfig", "stepName": "Update fixture password", "configs": []portalInput{
				{"pid": pid, "key": "fixtureSecret", "name": "Fixture Secret", "type": "string", "value": outValue},
			}}}}, 200)
		template := portalText(definition, "data")
		if definition["code"] != "200" || template == "" {
			t.Fatalf("original model save returned %v", definition["code"])
		}
		run := post(h, legacyappmodel.DeployPrefix+"/deployApp", portalInput{"amId": template, "jobName": "Environment key fixture", "timeOut": 120, "regions": "default"}, 200)
		job := portalText(run, "jobId")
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
		receipt := post(h, logs, portalInput{"jobId": job, "pageNum": 1, "pageSize": 10}, 200)
		entries, _ := receipt["data"].([]any)
		receiptText := marshalEngineering(entries)
		if receipt["code"] != "200" || len(entries) != 1 || !strings.Contains(receiptText, `"logType":"updateConfig"`) ||
			!strings.Contains(receiptText, `"status":"success"`) || strings.Contains(receiptText, outValue) {
			t.Fatal("authorized application did not get its own sanitized update receipt")
		}
		_, sealed := ciphertext(scope.server, label)
		if v, err := legacyobject.DecryptValue(sealed, []byte(tc.own)); err != nil || v != outValue {
			t.Fatal("selected environment's key could not decrypt its own update")
		}
		for _, wrong := range []string{tc.other, installedKey} {
			if _, err := legacyobject.DecryptValue(sealed, []byte(wrong)); err == nil {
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
		receipt := post(h, logs, portalInput{"jobId": jobs[pair[1]], "pageNum": 1, "pageSize": 10}, 200)
		entries, _ := receipt["data"].([]any)
		if receipt["code"] != "200" || len(entries) != 0 || strings.Contains(marshalEngineering(receipt), jobs[pair[1]]) {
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
		kind, id string
		data     portalInput
	}{
		{"ops_configlabel_t", "unregistered-label", portalInput{"confId": "unregistered-label", "labelName": label, "appId": absent}},
		{"ops_configparams_t", "unregistered-value", portalInput{"paramsId": "unregistered-value", "confId": "unregistered-label",
			"key": "fixtureSecret", "name": "Fixture Secret", "type": "pwd", "value": installedCipher}},
	} {
		if _, err := missing.db.ExecContext(ctx, "INSERT INTO legacy_config_center_docs(kind,id,payload) VALUES($1,$2,$3)", row.kind, row.id, marshalEngineering(row.data)); err != nil {
			t.Fatal(err)
		}
	}
	readLabel(h, label, "", false)
	selectEnv(h, "main")
	readLabel(h, "InstalledFixture", mainValue, true)
}
