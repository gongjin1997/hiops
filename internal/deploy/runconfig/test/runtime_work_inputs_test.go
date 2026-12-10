package runconfig_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"hiops/internal/keyring"
	"hiops/internal/store"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/runconfig"
)

func TestRuntimeWorkInputsSealedAndScoped(t *testing.T) {
	db := modelDB(t)
	if _, err := db.Exec(runconfig.RuntimeWorkSchema + `
 CREATE TABLE ` + store.LegacyTablePrefix + `engineering_snapshot_key(singleton boolean PRIMARY KEY, material bytea NOT NULL);
 INSERT INTO ` + store.LegacyTablePrefix + `engineering_snapshot_key VALUES(true,decode(repeat('56',32),'hex'));`); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	const private = "synthetic-runtime-input"
	work := runconfig.RuntimeWork{JobID: "new-job", AppID: "owner", Actor: "actor", Binding: "provider", Action: "/fixture/job/deploy",
		Inputs: map[string]contract.Document{
			"large":   {"key": "large", "type": "number", "value": json.Number("9007199254740993")},
			"private": {"key": "private", "type": "string", "mapped": true, "value": private, "options": []string{private}},
		}}
	job := contract.Document{"jobId": work.JobID, "appId": work.AppID, "createBy": work.Actor,
		"inputParams": runconfig.RuntimeWorkInputMetadata(work.Inputs, map[string]bool{"large": true})}
	inputMetadata := job["inputParams"].([]contract.Document)
	if len(inputMetadata) != 2 || inputMetadata[0]["key"] != "large" || inputMetadata[0]["type"] != "number" ||
		inputMetadata[0]["mapped"] != true || inputMetadata[1]["key"] != "private" || inputMetadata[1]["mapped"] != true {
		t.Fatal("public input metadata lost the ordered types or mapping flags")
	}
	for _, row := range inputMetadata {
		if len(row) != 3 || row["value"] != nil {
			t.Fatal("public input metadata retained a value or other input fields")
		}
	}
	svc := runconfig.New(contract.Service{DB: db})
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := contract.SaveDocument(ctx, tx, contract.ModelJobFamily, work.JobID, job); err != nil {
		t.Fatal(err)
	}
	if err := svc.CreateRuntimeWork(ctx, tx, work); err != nil {
		t.Fatal(err)
	}
	var stored, public []byte
	if err := tx.QueryRowContext(ctx, `SELECT w.sealed_inputs,d.payload FROM `+store.LegacyTablePrefix+`appmodel_runtime_work w
 JOIN `+store.LegacyTablePrefix+`deployment_doc d ON (d.family,d.id)=(w.family,w.job_id) WHERE w.job_id=$1`, work.JobID).Scan(&stored, &public); err != nil {
		t.Fatal(err)
	}
	if len(stored) < 2 || stored[0] != 2 || bytes.Contains(stored, []byte(private)) || bytes.Contains(public, []byte(private)) {
		t.Fatal("environment encryption or public input redaction was lost")
	}
	if _, found, err := svc.ReadRuntimeWork(ctx, tx, work.JobID, "foreign"); !found || err == nil {
		t.Fatal("foreign application could treat the private row as historical", err)
	}
	for _, changed := range []runconfig.RuntimeWork{
		{JobID: "other", AppID: work.AppID, Actor: work.Actor, Binding: work.Binding, Action: work.Action},
		{JobID: work.JobID, AppID: "other", Actor: work.Actor, Binding: work.Binding, Action: work.Action},
		{JobID: work.JobID, AppID: work.AppID, Actor: "other", Binding: work.Binding, Action: work.Action},
		{JobID: work.JobID, AppID: work.AppID, Actor: work.Actor, Binding: "other", Action: work.Action},
		{JobID: work.JobID, AppID: work.AppID, Actor: work.Actor, Binding: work.Binding, Action: "/other"},
	} {
		if _, err := keyring.OpenWorkInput(ctx, tx, "", changed.InputBinding(), stored); err == nil {
			t.Fatal("ciphertext could be opened with a different admission binding")
		}
	}
	noJob := work
	noJob.JobID = "wrong-family"
	if err := contract.SaveDocument(ctx, tx, contract.ModelFamily, noJob.JobID, contract.Document{"appId": work.AppID, "createBy": work.Actor}); err != nil {
		t.Fatal(err)
	}
	if err := svc.CreateRuntimeWork(ctx, tx, noJob); err == nil {
		t.Fatal("a non-job document acquired a runtime work row")
	}
	key, err := keyring.SelectWorkInputKey(ctx, tx, "")
	if err != nil {
		t.Fatal(err)
	}
	pending, err := key.Seal(work.RequestBinding("task", 0, "attempt"), "synthetic-request")
	if err != nil {
		t.Fatal(err)
	}
	if opened, err := keyring.OpenWorkInput(ctx, tx, "", work.RequestBinding("task", 0, "attempt"), pending); err != nil || opened != "synthetic-request" {
		t.Fatal("pending request could not be opened under its own binding", err)
	}
	for _, wrong := range []string{work.InputBinding(), work.RequestBinding("other", 0, "attempt"),
		work.RequestBinding("task", 1, "attempt"), work.RequestBinding("task", 0, "other")} {
		if _, err := keyring.OpenWorkInput(ctx, tx, "", wrong, pending); err == nil {
			t.Fatal("pending request could be opened under a different task, item, attempt or domain")
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE `+store.LegacyTablePrefix+`appmodel_runtime_work SET pending_task='task',pending_item=0,pending_attempt='attempt',pending_request=$2 WHERE job_id=$1`,
		work.JobID, pending); err != nil {
		t.Fatal(err)
	}
	svc.CredentialKey = strings.Repeat("78", 32)
	decoded, found, err := svc.ReadRuntimeWork(ctx, tx, work.JobID, work.AppID)
	if err != nil || !found || decoded.Inputs["private"]["value"] != private || decoded.Inputs["large"]["value"] != json.Number("9007199254740993") {
		t.Fatal("work input lost the environment mode, original string, or numeric precision", err)
	}
	if err := svc.UpdateRuntimeWorkInputs(ctx, tx, decoded, nil); err != nil {
		t.Fatal(err)
	}
	updated, found, err := svc.ReadRuntimeWork(ctx, tx, work.JobID, work.AppID)
	if err != nil || !found || len(updated.Inputs) != 0 || updated.PendingTask.String != "task" || !updated.PendingItem.Valid ||
		updated.PendingItem.Int64 != 0 || updated.PendingAttempt.String != "attempt" || !bytes.Equal(updated.PendingRequest, pending) {
		t.Fatal("updating work inputs changed the separate pending request", err)
	}
	if err := tx.QueryRowContext(ctx, `SELECT sealed_inputs FROM `+store.LegacyTablePrefix+`appmodel_runtime_work WHERE job_id=$1`, work.JobID).Scan(&stored); err != nil || len(stored) == 0 || stored[0] != 1 {
		t.Fatal("configured installation key did not take precedence on a new seal", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND id=$2`, contract.ModelJobFamily, work.JobID); err != nil {
		t.Fatal(err)
	}
	if _, found, err := svc.ReadRuntimeWork(ctx, tx, work.JobID, work.AppID); err != nil || found {
		t.Fatal("deleting the parent job did not cascade", err)
	}
	historical := contract.Document{"jobId": "old-job", "appId": work.AppID, "inputParams": []any{map[string]any{"key": "old", "value": "historical"}}}
	if err := contract.SaveDocument(ctx, tx, contract.ModelJobFamily, "old-job", historical); err != nil {
		t.Fatal(err)
	}
	if _, found, err := svc.ReadRuntimeWork(ctx, tx, "old-job", work.AppID); err != nil || found {
		t.Fatal("historical document was treated as trusted runtime work", err)
	}
	inputs, err := runconfig.ReadDeploymentInputs(historical)
	if err != nil || inputs["old"]["value"] != "historical" {
		t.Fatal("historical plaintext input could not be read", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}
