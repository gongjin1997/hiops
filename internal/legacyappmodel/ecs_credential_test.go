package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
)

const ecsCredentialFixtureValue = "Synthetic!BootPassword921"

func ecsCredentialFixtureModel(id, name, password string) document {
	return document{
		"amId": id, "amName": name, "amVersion": "1.0", "amType": "app", "share": "N",
		"steps": []any{map[string]any{
			"stepName": "Create test ECS", "stepType": ecsStepType, "sourceName": "fixture-stack", "name": "fixture-host",
			"volumetype": "SSD", "volumeSize": 40, "flavorRef": "fixture-flavor", "count": 1,
			"adminPass": password, "outParam": "fixtureHosts",
		}},
	}
}

func writeECSCredentialTestModel(t *testing.T, svc service, app, id, name, value string, update bool, expected error) {
	t.Helper()
	ctx := context.Background()
	tx, err := svc.lockWrites(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	err = persistModelFields(ctx, tx, app, "tester", id, ecsCredentialFixtureModel(id, name, value), update, svc.credentialKey)
	if !errors.Is(err, expected) {
		t.Fatalf("model write returned an unexpected error: %v", err)
	}
	if err == nil {
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
}

func readECSCredentialTestModel(t *testing.T, svc service, app, id string) document {
	t.Helper()
	ctx := context.Background()
	tx, err := svc.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	loaded, err := findDocument(ctx, tx, modelFamily, id, "amId", app, false)
	if err != nil {
		t.Fatal(err)
	}
	return loaded
}

func rawECSCredentialField(model document) string {
	return model.objects("steps")[0].string("adminPass")
}

func TestECSCredentialPostgresModelLifecycle(t *testing.T) {
	db := modelDB(t)
	ctx := context.Background()
	svc := service{db: db}
	const app, id = "fixture-app", "fixture-model"
	// This test schema initially has no migration-managed key.
	writeECSCredentialTestModel(t, svc, app, id, "Fixture Model", ecsCredentialFixtureValue, false, errECSCredential)
	if _, err := db.Exec(`
CREATE TABLE liveops_engineering_snapshot_key(singleton boolean PRIMARY KEY, material bytea NOT NULL);
INSERT INTO liveops_engineering_snapshot_key VALUES (true, decode(repeat('41', 32), 'hex'));`); err != nil {
		t.Fatal(err)
	}
	writeECSCredentialTestModel(t, svc, app, id, "Fixture Model", ecsCredentialFixtureValue, false, nil)
	loaded := readECSCredentialTestModel(t, svc, app, id)
	first := rawECSCredentialField(loaded)
	if !ecsCredentialHandle(first) || first == ecsCredentialFixtureValue {
		t.Fatal("model did not store an opaque ECS credential handle")
	}
	var storedModel, encryptedRecord string
	if err := db.QueryRow(`SELECT payload::text FROM liveops_deployment_doc WHERE family=$1 AND id=$2`, modelFamily, id).Scan(&storedModel); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT payload::text FROM liveops_deployment_doc WHERE family=$1 AND id=$2`,
		ecsCredentialFamily, ecsCredentialDocumentID(app, id)).Scan(&encryptedRecord); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(storedModel, ecsCredentialFixtureValue) || strings.Contains(encryptedRecord, ecsCredentialFixtureValue) {
		t.Fatal("a PostgreSQL template record contains the literal")
	}
	tx, err := svc.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if v, err := svc.ecsPlanPassword(ctx, tx, app, id, first); err != nil || v != ecsCredentialFixtureValue {
		t.Fatal("admission did not recover the protected value")
	}
	if _, err := svc.ecsPlanPassword(ctx, tx, "other-app", id, first); !errors.Is(err, errECSCredential) {
		t.Fatal("another application could use the protected value")
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	writeECSCredentialTestModel(t, svc, app, id, "Fixture Model Renamed", first, true, nil)
	if got := rawECSCredentialField(readECSCredentialTestModel(t, svc, app, id)); got != first {
		t.Fatal("editing unrelated fields did not retain the value")
	}
	writeECSCredentialTestModel(t, svc, app, "clone", "Clone", first, false, errECSCredential)
	writeECSCredentialTestModel(t, svc, app, id, "Fixture Model Renamed", ecsCredentialPrefix+strings.Repeat("0", 32), true, errECSCredential)
	const replaced = "Synthetic!Replacement701"
	writeECSCredentialTestModel(t, svc, app, id, "Fixture Model Renamed", replaced, true, nil)
	second := rawECSCredentialField(readECSCredentialTestModel(t, svc, app, id))
	if second == first || !ecsCredentialHandle(second) {
		t.Fatal("replacement did not rotate the reference")
	}
	tx, err = db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ecsPlanPassword(ctx, tx, app, id, first); !errors.Is(err, errECSCredential) {
		t.Fatal("replaced reference still resolves")
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	request := httptest.NewRequest("GET", "/", nil)
	request.Header.Set("appid", app)
	for _, archive := range []bool{false, true} {
		data, _, err := svc.modelDownload(request, id, archive)
		if err != nil {
			t.Fatal(err)
		}
		var file templateFile
		if archive {
			file, err = readTemplateArchive(data)
		} else {
			file.doc, err = decodeDocument(data)
		}
		if err != nil {
			t.Fatal(err)
		}
		field := rawECSCredentialField(file.doc)
		if !ecsCredentialExpression(field) || field == replaced || ecsCredentialHandle(field) {
			t.Fatal("portable export did not expose a neutral deployment variable")
		}
		if !archive {
			file.doc["amId"], file.doc["amName"] = "portable", "Portable Clone"
			tx, err := svc.lockWrites(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := importModelDocument(ctx, tx, app, "tester", file, svc.credentialKey); err != nil {
				_ = tx.Rollback()
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			if rawECSCredentialField(readECSCredentialTestModel(t, svc, app, "portable")) != field {
				t.Fatal("portable import changed the generated variable")
			}
		}
	}
	if _, err := svc.delete(request, document{"amIds": []any{id}}); err != nil {
		t.Fatal(err)
	}
	var remaining int
	if err := db.QueryRow(`SELECT count(*) FROM liveops_deployment_doc WHERE family=$1 AND id=$2`,
		ecsCredentialFamily, ecsCredentialDocumentID(app, id)).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatal("deleted model retained its credential")
	}
}

func TestECSCredentialPostgresHistoricalProjectionAndPush(t *testing.T) {
	db := modelDB(t)
	ctx := context.Background()
	svc := service{db: db, credentialKey: strings.Repeat("42", 32)}
	const app, id = "fixture-app", "historical-model"
	tx, err := svc.lockWrites(ctx)
	if err != nil {
		t.Fatal(err)
	}
	legacy := ecsCredentialFixtureModel(id, "Historical", ecsCredentialFixtureValue)
	legacy["appId"] = app
	if err := saveDocument(ctx, tx, modelFamily, id, legacy); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest("POST", "/", nil)
	request.Header.Set("appid", app)
	query, err := svc.query(request, document{"amIds": []any{id}})
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(query.Data)
	if err != nil || strings.Contains(string(body), ecsCredentialFixtureValue) || !strings.Contains(string(body), ecsLegacyMaskPrefix) {
		t.Fatal("historical model query did not protect the saved literal")
	}
	tx, err = svc.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	push, err := prepareModelPush(ctx, tx, "fixture/", app, readECSCredentialTestModel(t, svc, app, id))
	if err != nil || len(push.objects) != 1 || strings.Contains(string(push.objects[0].body), ecsCredentialFixtureValue) {
		_ = tx.Rollback()
		t.Fatal("historical model push did not redact the literal")
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	mask := ecsLegacyMask(app, id, 0)
	writeECSCredentialTestModel(t, svc, app, "new-model", "New", mask, false, errECSCredential)
	writeECSCredentialTestModel(t, svc, app, id, "Historical", mask, true, nil)
	first := rawECSCredentialField(readECSCredentialTestModel(t, svc, app, id))
	if !ecsCredentialHandle(first) || first == mask {
		t.Fatal("saving historical model did not replace clear storage")
	}
	writeECSCredentialTestModel(t, service{db: db}, app, id, "Historical", first, true, errECSCredential)
}

func TestECSCredentialPostgresInlineYAMLAndGroupExport(t *testing.T) {
	ctx := context.Background()
	svc := service{db: modelDB(t), credentialKey: strings.Repeat("42", 32)}
	const app = "fixture-app"
	yaml := `
amId: yaml-model
amName: Inline YAML
amVersion: "1.0"
amType: app
steps:
  - stepName: Create fixture ECS
    stepType: createEcs
    sourceName: yaml-source
    name: yaml-host
    flavorRef: fixture-flavor
    volumetype: SSD
    volumeSize: 40
    count: 1
    adminPass: ` + ecsCredentialFixtureValue + `
    outParam: yamlHosts
`
	model, err := decodeIACTemplate("yaml", yaml)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := svc.lockWrites(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := installIACTemplateModels(ctx, tx, app, "tester", []document{model}, svc.credentialKey); err != nil {
		t.Fatal(err)
	}
	const groupID = "fixture-group"
	group := document{
		"id": groupID, "appId": app, "groupName": "Fixture Group", "groupVersion": "1.0",
		"amMembers": []any{map[string]any{"amId": "yaml-model"}},
	}
	if err := saveDocument(ctx, tx, modelGroupFamily, groupID, group); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	loaded := readECSCredentialTestModel(t, svc, app, "yaml-model")
	if field := rawECSCredentialField(loaded); !ecsCredentialHandle(field) {
		t.Fatal("inline YAML stored an unprotected literal")
	}
	read, err := svc.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer read.Rollback()
	_, members, err := groupArchiveMembers(ctx, read, app, groupID)
	if err != nil || len(members) != 1 {
		t.Fatal("group export did not include exactly its declared model")
	}
	if field := rawECSCredentialField(members[0]); !ecsCredentialExpression(field) || ecsCredentialHandle(field) {
		t.Fatal("group export did not convert the literal to a deployment variable")
	}
}
