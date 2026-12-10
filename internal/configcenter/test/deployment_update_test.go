package configcenter_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestUpdateDeploymentConfigsPostgres(t *testing.T) {
	db := temporaryDB(t)
	ctx := t.Context()
	opts := Options{WorkKey: "0123456789abcdef"}
	populateDeploymentConfigs(t, db)
	changes := []document{
		deploymentConfigInput("p-url", "serviceUrl", "Service URL", "string", "updated"),
		deploymentConfigInput("p-json", "rules", "Rules", "json", document{"limit": 2}),
		deploymentConfigInput("p-hosts", "nodes", "Nodes", "hosts", `[{"hostName":"fixture-host","ip":"192.0.2.8"}]`),
		deploymentConfigInput("p-secret", "secret", "Secret", "string", "fixture-value"),
		deploymentConfigInput("p-url", "previousKey", "Previous Name", "previous-type", "last"),
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := UpdateDeploymentConfigs(ctx, tx, opts, "fixture-app", "fixture-actor", "fixture-label", changes); err != nil {
		t.Fatal(err)
	}
	if readDeploymentConfig(t, db, "p-url")["value"] != "initial" {
		t.Fatal("an uncommitted model update became visible")
	}
	if row := readDeploymentConfig(t, tx, "p-url"); row["value"] != "last" || row["lastUpdatedDate"] == "before" || row["lastUpdatedBy"] != "previous" ||
		text(row["version"]) != "8" || row["name"] != "Service URL" || row["confId"] != "fixture-label" {
		t.Fatal("update changed existing metadata or did not honor the original last value")
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if value := text(readDeploymentConfig(t, db, "p-json")["value"]); object(value) == nil || object(value)["limit"] != json.Number("2") {
		t.Fatal("typed JSON did not preserve object shape and numeric value")
	}
	hosts := array(readDeploymentConfig(t, db, "p-hosts")["value"])
	if len(hosts) != 1 || object(hosts[0])["ip"] != "192.0.2.8" {
		t.Fatal("legacy JSON-encoded hosts did not retain the host data")
	}
	encrypted := text(readDeploymentConfig(t, db, "p-secret")["value"])
	if !strings.HasPrefix(encrypted, encryptedPrefix) || decryptPassword(encrypted, opts.WorkKey) != "fixture-value" {
		t.Fatal("password was not stored in the configuration center's sealed format")
	}
	for _, tc := range []struct {
		name, label string
		opts        Options
		change      document
	}{
		{"foreign label", "", opts, deploymentConfigInput("p-foreign", "outside", "Outside", "string", "blocked")},
		{"foreign explicit parameter owner", "", opts, deploymentConfigInput("p-spoofed", "outside", "Outside", "string", "blocked")},
		{"wrong label", "fixture-other-label", opts, deploymentConfigInput("p-hosts", "nodes", "Nodes", "hosts", hosts)},
		{"wrong row label", "", opts, document{"pid": "p-hosts", "key": "nodes", "name": "Nodes", "type": "hosts", "value": hosts, "confId": "fixture-other-label"}},
		{"unknown parameter", "", opts, deploymentConfigInput("p-missing", "missing", "Missing", "string", "blocked")},
		{"missing label", "", opts, deploymentConfigInput("p-orphan", "orphan", "Orphan", "string", "blocked")},
		{"empty value", "", opts, deploymentConfigInput("p-json", "rules", "Rules", "json", "")},
		{"null entry", "", opts, nil},
		{"missing work key", "", Options{}, deploymentConfigInput("p-secret", "secret", "Secret", "pwd", "fixture-value")},
		{"invalid ciphertext", "", opts, deploymentConfigInput("p-secret", "secret", "Secret", "pwd", encryptedPrefix+"invalid")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			previous := readDeploymentConfig(t, db, "p-url")
			tx, err := db.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			rows := []document{deploymentConfigInput("p-url", "serviceUrl", "Service URL", "string", "must-not-persist"), tc.change}
			var rejected DeploymentConfigRejection
			if err := UpdateDeploymentConfigs(t.Context(), tx, tc.opts, "fixture-app", "fixture-actor", tc.label, rows); !errors.As(err, &rejected) {
				t.Fatalf("expected business rejection, got %v", err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(previous, readDeploymentConfig(t, db, "p-url")) {
				t.Fatal("rejected batch partially saved the first item")
			}
		})
	}
	// The historic source may have no document PID in its payload. The
	// stored database identifier and actual label still bind the target.
	if _, err := db.Exec("UPDATE legacy_config_center_docs SET payload=payload-'paramsId' WHERE kind=$1 AND id=$2", configs.Index(), "p-json"); err != nil {
		t.Fatal(err)
	}
	historical, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer historical.Rollback()
	oldValue := "{{ opaque JSON template text }}"
	newHosts := `[{"generatedHosts":"template marker {% preserved %}"}]`
	rows := []document{
		{"pid": "p-json", "value": oldValue},
		{"pid": "p-hosts", "value": newHosts},
	}
	if err := UpdateDeploymentConfigs(ctx, historical, opts, "fixture-app", "fixture-actor", "", rows); err != nil {
		t.Fatal(err)
	}
	if err := historical.Commit(); err != nil {
		t.Fatal(err)
	}
	if row := readDeploymentConfig(t, db, "p-json"); row["value"] != oldValue || row["paramsId"] != nil || row["appId"] != "" {
		t.Fatal("the historical database ID or exact JSON value was lost")
	}
	if row := readDeploymentConfig(t, db, "p-hosts"); row["value"] != newHosts {
		t.Fatal("the original update route should preserve serialized hosts")
	}

	previous := readDeploymentConfig(t, db, "p-url")
	rolledBack, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rolledBack.Rollback()
	if err := UpdateDeploymentConfigs(ctx, rolledBack, opts, "fixture-app", "fixture-actor", "", changes[:1]); err != nil {
		t.Fatal(err)
	}
	if err := rolledBack.Rollback(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(previous, readDeploymentConfig(t, db, "p-url")) {
		t.Fatal("rolling back the model receipt failed to roll back the configuration")
	}
}

func TestUpdateConfByAppOriginalHTTPPostgres(t *testing.T) {
	db := temporaryDB(t)
	populateDeploymentConfigs(t, db)
	mux := http.NewServeMux()
	Register(mux, db, nil, Options{WorkKey: "0123456789abcdef"})
	post := func(want string, list []document) {
		t.Helper()
		body, err := json.Marshal(document{"configs": list, "appId": "foreign-app"})
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, DeploymentConfigUpdatePath, bytes.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Appid", "fixture-app")
		request.Header.Set("X-User-Appid", "foreign-app")
		request.Header.Set("Userid", "fixture-actor")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, request)
		out, err := decodeDocument(rec.Body.Bytes())
		if err != nil || rec.Code != http.StatusOK || out["code"] != want {
			t.Fatalf("unexpected original status %d / %v: %v", rec.Code, out["code"], err)
		}
	}
	post("201", nil)
	post("201", []document{})
	post("200", []document{nil})
	post("200", []document{{"pid": "  ", "value": "skip blank id"}})
	post("201", []document{{"pid": "", "value": "reject missing id"}})
	post("200", []document{nil, {"pid": "p-url", "value": "legacy update", "key": "ignored display alias"}})
	post("201", []document{{"pid": "p-url", "value": "must rollback"}, {"pid": "p-missing", "value": "absent"}})
	post("200", []document{{"pid": "p-json", "value": "legacy opaque payload"}})
	post("201", []document{{"pid": "p-url", "value": "must rollback"}, {"pid": "p-foreign", "value": "forbidden"}})
	if readDeploymentConfig(t, db, "p-url")["value"] != "legacy update" || readDeploymentConfig(t, db, "p-foreign")["value"] != "initial" ||
		readDeploymentConfig(t, db, "p-json")["value"] != "legacy opaque payload" {
		t.Fatal("original contract lost the accepted update or saved a partial cross-app write")
	}
}

func deploymentConfigInput(id, key, name, kind string, value any) document {
	return document{"pid": id, "key": key, "name": name, "type": kind, "value": value}
}

func populateDeploymentConfigs(t *testing.T, db *sql.DB) {
	t.Helper()
	ctx := t.Context()
	for _, label := range []document{
		{"confId": "fixture-label", "appId": "fixture-app"},
		{"confId": "fixture-other-label", "appId": "fixture-app"},
		{"confId": "foreign-label", "appId": "foreign-app"},
	} {
		if err := insert(ctx, db, labels, label); err != nil {
			t.Fatal(err)
		}
	}
	for _, record := range []struct{ id, conf, key, name, kind, app string }{
		{"p-url", "fixture-label", "serviceUrl", "Service URL", "string", ""},
		{"p-json", "fixture-label", "rules", "Rules", "json", ""},
		{"p-hosts", "fixture-label", "nodes", "Nodes", "hosts", ""},
		{"p-secret", "fixture-label", "secret", "Secret", "pwd", ""},
		{"p-orphan", "absent-label", "orphan", "Orphan", "string", ""},
		{"p-foreign", "foreign-label", "outside", "Outside", "string", "foreign-app"},
		{"p-spoofed", "fixture-label", "outside", "Outside", "string", "foreign-app"},
	} {
		row := document{"paramsId": record.id, "confId": record.conf, "key": record.key, "name": record.name, "type": record.kind,
			"value": "initial", "version": 8, "lastUpdatedBy": "previous", "lastUpdatedDate": "before"}
		if record.id == "p-json" || record.app != "" {
			row["appId"] = record.app
		}
		if err := insert(ctx, db, configs, row); err != nil {
			t.Fatal(err)
		}
	}
}

func readDeploymentConfig(t *testing.T, db dbRunner, id string) document {
	t.Helper()
	row, err := get(t.Context(), db, configs, id)
	if err != nil || row == nil {
		t.Fatalf("failed reading persisted configuration %s: %v", id, err)
	}
	return row
}

func TestDeploymentConfigWriteLocksAcrossEnvironmentsPostgres(t *testing.T) {
	a, b := temporaryDB(t), temporaryDB(t)
	begin := func(db *sql.DB) *sql.Tx {
		t.Helper()
		tx, err := db.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { tx.Rollback() })
		return tx
	}
	probe := func(db *sql.DB, want bool) {
		t.Helper()
		tx := begin(db)
		yes, err := TryLockDeploymentConfigs(t.Context(), tx)
		if err != nil || yes != want {
			t.Fatalf("configuration write lock: got %t want %t: %v", yes, want, err)
		}
		tx.Rollback()
	}
	older := begin(a)
	if _, err := older.Exec("SELECT pg_advisory_xact_lock(" + configCompatibilityLock + ")"); err != nil {
		t.Fatal(err)
	}
	probe(a, false)
	probe(b, false)
	if err := older.Rollback(); err != nil {
		t.Fatal(err)
	}
	held := begin(a)
	if err := lockConfigCenterWrites(t.Context(), held); err != nil {
		t.Fatal(err)
	}
	probe(a, false)
	probe(b, true)
	if err := held.Commit(); err != nil {
		t.Fatal(err)
	}
	probe(a, true)
}
