package group_test

import (
	"net/http"
	"strings"
	"testing"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/model"
)

func TestRetainedStepRegistryAndRetiredSteps(t *testing.T) {
	expected := []string{
		"addGroup", "addUser", "app", "common", "copyFile",
		"createStack", "delGroup", "delUser", "deleteFile", "installMinion",
		"script", "sedProfile", "sendAPI", "sendFile", "sleepStep",
		"sqlTool", "startStep", "uncompress", "updateConfig", "updatePermissions",
		"updateUser",
	}
	if len(model.StepRules) != len(expected) {
		t.Fatalf("retained step registry count = %d, want %d", len(model.StepRules), len(expected))
	}
	for _, kind := range expected {
		if !model.IsActiveStepType(kind) {
			t.Fatalf("expected retained step type %q to be active", kind)
		}
	}
	if model.IsActiveStepType("retiredCloudStep") {
		t.Fatal("retired step type must not be active")
	}

	err := model.ValidateStep(contract.Document{"stepName": "legacy-step", "stepType": "retiredCloudStep"})
	if err == nil || !strings.Contains(err.Error(), contract.RetiredStepTypeLabel) {
		t.Fatalf("validateStep for retired type = %v, want %q", err, contract.RetiredStepTypeLabel)
	}

	steps := []contract.Document{
		{"stepName": "active", "stepType": "startStep"},
		{"stepName": "old-cloud", "stepType": "retiredCloudStep"},
	}
	model.AnnotateRetiredSteps(steps)
	if steps[0]["retired"] != nil {
		t.Fatalf("active step should not be marked retired: %#v", steps[0])
	}
	if steps[1]["retired"] != true || steps[1]["stepStatus"] != "retired" || steps[1].String("stepTypeLabel") != contract.RetiredStepTypeLabel {
		t.Fatalf("retired step annotation mismatch: %#v", steps[1])
	}
}

func TestRetiredStepTemplateQueryAndDeployPostgres(t *testing.T) {
	db := modelDB(t)
	mux := http.NewServeMux()
	registerGroupMux(mux, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, mux)

	// Saving a template with a retired step type must fail with the retired label.
	saveOut := call("POST", contract.Prefix+"/save", "owner", `{
		"amName":"blocked-retired","amVersion":"1.0","amType":"app","share":"N",
		"steps":[{"stepName":"retired-step","stepType":"retiredCloudStep"}]
	}`, "201")
	if !strings.Contains(saveOut.String("msg"), contract.RetiredStepTypeLabel) {
		t.Fatalf("expected retired label in save error, got %v", saveOut)
	}

	// Historical template already stored in DB must remain readable and annotated.
	ctx := t.Context()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := contract.SaveDocument(ctx, tx, contract.ModelFamily, "hist-retired-model", contract.Document{
		"amId": "hist-retired-model", "appId": "owner", "amName": "historical-model",
		"amVersion": "1.0", "amType": "app", "share": "N",
		"steps": []contract.Document{
			{"stepName": "start", "stepType": "startStep"},
			{"stepName": "old-step", "stepType": "retiredCloudStep"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	queried := call("POST", contract.Prefix+"/query", "owner", `{"amId":"hist-retired-model"}`, "200")
	models := queried.Objects("data")
	if len(models) != 1 {
		t.Fatalf("expected 1 historical model, got %d", len(models))
	}
	steps := models[0].Objects("steps")
	if len(steps) != 2 {
		t.Fatalf("expected 2 steps, got %d", len(steps))
	}
	if steps[0]["retired"] != nil {
		t.Fatalf("active step marked retired: %#v", steps[0])
	}
	if steps[1]["retired"] != true || steps[1]["stepStatus"] != "retired" || steps[1].String("stepTypeLabel") != contract.RetiredStepTypeLabel {
		t.Fatalf("historical retired step not annotated: %#v", steps[1])
	}

	// Querying via versioned model API must also annotate retired steps.
	verOut := call("POST", contract.AppModelVersionPrefix+"/queryVersion", "owner", `{"amId":"hist-retired-model","amVersion":"1.0"}`, "200")
	verData := contract.ObjectField(verOut, "data")
	verSteps := verData.Objects("steps")
	if len(verSteps) != 2 || verSteps[1]["retired"] != true || verSteps[1].String("stepTypeLabel") != contract.RetiredStepTypeLabel {
		t.Fatalf("versioned query did not annotate retired step: %#v", verData)
	}

	// Deploying an active historical template with a non-disabled retired step must fail cleanly.
	deployOut := call("POST", contract.DeployPrefix+"/deployApp", "owner", `{
		"amId":"hist-retired-model","jobName":"deploy-retired","regions":"default","timeOut":"60"
	}`, "201")
	if !strings.Contains(deployOut.String("msg"), contract.RetiredStepTypeLabel) {
		t.Fatalf("expected retired label in deploy error, got %v", deployOut)
	}
}
