package deploy

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"hiops/internal/objectstore"
	"hiops/internal/store"
)

func TestRuntimeWorkInputsSealedAndScoped(t *testing.T) {
	db := modelDB(t)
	if _, err := db.Exec(RuntimeWorkSchema + `
 CREATE TABLE ` + store.LegacyTablePrefix + `engineering_snapshot_key(singleton boolean PRIMARY KEY, material bytea NOT NULL);
 INSERT INTO ` + store.LegacyTablePrefix + `engineering_snapshot_key VALUES(true,decode(repeat('56',32),'hex'));`); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	const private = "synthetic-runtime-input"
	work := runtimeWork{jobID: "new-job", appID: "owner", actor: "actor", binding: "provider", action: "/fixture/job/deploy",
		inputs: map[string]document{
			"large":   {"key": "large", "type": "number", "value": json.Number("9007199254740993")},
			"private": {"key": "private", "type": "string", "mapped": true, "value": private, "options": []string{private}},
		}}
	job := document{"jobId": work.jobID, "appId": work.appID, "createBy": work.actor,
		"inputParams": runtimeWorkInputMetadata(work.inputs, map[string]bool{"large": true})}
	inputMetadata := job["inputParams"].([]document)
	if len(inputMetadata) != 2 || inputMetadata[0]["key"] != "large" || inputMetadata[0]["type"] != "number" ||
		inputMetadata[0]["mapped"] != true || inputMetadata[1]["key"] != "private" || inputMetadata[1]["mapped"] != true {
		t.Fatal("public input metadata lost the ordered types or mapping flags")
	}
	for _, row := range inputMetadata {
		if len(row) != 3 || row["value"] != nil {
			t.Fatal("public input metadata retained a value or other input fields")
		}
	}
	svc := service{db: db}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := saveDocument(ctx, tx, modelJobFamily, work.jobID, job); err != nil {
		t.Fatal(err)
	}
	if err := svc.createRuntimeWork(ctx, tx, work); err != nil {
		t.Fatal(err)
	}
	var stored, public []byte
	if err := tx.QueryRowContext(ctx, `SELECT w.sealed_inputs,d.payload FROM `+store.LegacyTablePrefix+`appmodel_runtime_work w
 JOIN `+store.LegacyTablePrefix+`deployment_doc d ON (d.family,d.id)=(w.family,w.job_id) WHERE w.job_id=$1`, work.jobID).Scan(&stored, &public); err != nil {
		t.Fatal(err)
	}
	if len(stored) < 2 || stored[0] != 2 || bytes.Contains(stored, []byte(private)) || bytes.Contains(public, []byte(private)) {
		t.Fatal("environment encryption or public input redaction was lost")
	}
	if _, found, err := svc.readRuntimeWork(ctx, tx, work.jobID, "foreign"); !found || err == nil {
		t.Fatal("foreign application could treat the private row as historical", err)
	}
	for _, changed := range []runtimeWork{
		{jobID: "other", appID: work.appID, actor: work.actor, binding: work.binding, action: work.action},
		{jobID: work.jobID, appID: "other", actor: work.actor, binding: work.binding, action: work.action},
		{jobID: work.jobID, appID: work.appID, actor: "other", binding: work.binding, action: work.action},
		{jobID: work.jobID, appID: work.appID, actor: work.actor, binding: "other", action: work.action},
		{jobID: work.jobID, appID: work.appID, actor: work.actor, binding: work.binding, action: "/other"},
	} {
		if _, err := objectstore.OpenWorkInput(ctx, tx, "", changed.inputBinding(), stored); err == nil {
			t.Fatal("ciphertext could be opened with a different admission binding")
		}
	}
	noJob := work
	noJob.jobID = "wrong-family"
	if err := saveDocument(ctx, tx, modelFamily, noJob.jobID, document{"appId": work.appID, "createBy": work.actor}); err != nil {
		t.Fatal(err)
	}
	if err := svc.createRuntimeWork(ctx, tx, noJob); err == nil {
		t.Fatal("a non-job document acquired a runtime work row")
	}
	key, err := objectstore.SelectWorkInputKey(ctx, tx, "")
	if err != nil {
		t.Fatal(err)
	}
	pending, err := key.Seal(work.requestBinding("task", 0, "attempt"), "synthetic-request")
	if err != nil {
		t.Fatal(err)
	}
	if opened, err := objectstore.OpenWorkInput(ctx, tx, "", work.requestBinding("task", 0, "attempt"), pending); err != nil || opened != "synthetic-request" {
		t.Fatal("pending request could not be opened under its own binding", err)
	}
	for _, wrong := range []string{work.inputBinding(), work.requestBinding("other", 0, "attempt"),
		work.requestBinding("task", 1, "attempt"), work.requestBinding("task", 0, "other")} {
		if _, err := objectstore.OpenWorkInput(ctx, tx, "", wrong, pending); err == nil {
			t.Fatal("pending request could be opened under a different task, item, attempt or domain")
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE `+store.LegacyTablePrefix+`appmodel_runtime_work SET pending_task='task',pending_item=0,pending_attempt='attempt',pending_request=$2 WHERE job_id=$1`,
		work.jobID, pending); err != nil {
		t.Fatal(err)
	}
	svc.credentialKey = strings.Repeat("78", 32)
	decoded, found, err := svc.readRuntimeWork(ctx, tx, work.jobID, work.appID)
	if err != nil || !found || decoded.inputs["private"]["value"] != private || decoded.inputs["large"]["value"] != json.Number("9007199254740993") {
		t.Fatal("work input lost the environment mode, original string, or numeric precision", err)
	}
	if err := svc.updateRuntimeWorkInputs(ctx, tx, decoded, nil); err != nil {
		t.Fatal(err)
	}
	updated, found, err := svc.readRuntimeWork(ctx, tx, work.jobID, work.appID)
	if err != nil || !found || len(updated.inputs) != 0 || updated.pendingTask.String != "task" || !updated.pendingItem.Valid ||
		updated.pendingItem.Int64 != 0 || updated.pendingAttempt.String != "attempt" || !bytes.Equal(updated.pendingRequest, pending) {
		t.Fatal("updating work inputs changed the separate pending request", err)
	}
	if err := tx.QueryRowContext(ctx, `SELECT sealed_inputs FROM `+store.LegacyTablePrefix+`appmodel_runtime_work WHERE job_id=$1`, work.jobID).Scan(&stored); err != nil || len(stored) == 0 || stored[0] != 1 {
		t.Fatal("configured installation key did not take precedence on a new seal", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND id=$2`, modelJobFamily, work.jobID); err != nil {
		t.Fatal(err)
	}
	if _, found, err := svc.readRuntimeWork(ctx, tx, work.jobID, work.appID); err != nil || found {
		t.Fatal("deleting the parent job did not cascade", err)
	}
	historical := document{"jobId": "old-job", "appId": work.appID, "inputParams": []any{map[string]any{"key": "old", "value": "historical"}}}
	if err := saveDocument(ctx, tx, modelJobFamily, "old-job", historical); err != nil {
		t.Fatal(err)
	}
	if _, found, err := svc.readRuntimeWork(ctx, tx, "old-job", work.appID); err != nil || found {
		t.Fatal("historical document was treated as trusted runtime work", err)
	}
	inputs, err := readDeploymentInputs(historical)
	if err != nil || inputs["old"]["value"] != "historical" {
		t.Fatal("historical plaintext input could not be read", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}
