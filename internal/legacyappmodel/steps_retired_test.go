package legacyappmodel

import (
	"net/http"
	"strings"
	"testing"
)

func TestRetainedStepRegistryAndRetiredSteps(t *testing.T) {
	expected := []string{
		"addGroup", "addUser", "app", "common", "copyFile",
		"createStack", "delGroup", "delUser", "deleteFile", "installMinion",
		"script", "sedProfile", "sendAPI", "sendFile", "sleepStep",
		"sqlTool", "startStep", "uncompress", "updateConfig", "updatePermissions",
		"updateUser",
	}
	if len(stepRules) != len(expected) {
		t.Fatalf("retained step registry count = %d, want %d", len(stepRules), len(expected))
	}
	for _, kind := range expected {
		if !isActiveStepType(kind) {
			t.Fatalf("expected retained step type %q to be active", kind)
		}
	}
	if isActiveStepType("retiredCloudStep") {
		t.Fatal("retired step type must not be active")
	}

	err := validateStep(document{"stepName": "legacy-step", "stepType": "retiredCloudStep"})
	if err == nil || !strings.Contains(err.Error(), retiredStepTypeLabel) {
		t.Fatalf("validateStep for retired type = %v, want %q", err, retiredStepTypeLabel)
	}

	steps := []document{
		{"stepName": "active", "stepType": "startStep"},
		{"stepName": "old-cloud", "stepType": "retiredCloudStep"},
	}
	annotateRetiredSteps(steps)
	if steps[0]["retired"] != nil {
		t.Fatalf("active step should not be marked retired: %#v", steps[0])
	}
	if steps[1]["retired"] != true || steps[1]["stepStatus"] != "retired" || steps[1].string("stepTypeLabel") != retiredStepTypeLabel {
		t.Fatalf("retired step annotation mismatch: %#v", steps[1])
	}
}

func TestRetiredStepTemplateQueryAndDeployPostgres(t *testing.T) {
	db := modelDB(t)
	mux := http.NewServeMux()
	Register(mux, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, mux)

	// Saving a template with a retired step type must fail with the retired label.
	saveOut := call("POST", Prefix+"/save", "owner", `{
		"amName":"blocked-retired","amVersion":"1.0","amType":"app","share":"N",
		"steps":[{"stepName":"retired-step","stepType":"retiredCloudStep"}]
	}`, "201")
	if !strings.Contains(saveOut.string("msg"), retiredStepTypeLabel) {
		t.Fatalf("expected retired label in save error, got %v", saveOut)
	}

	// Historical template already stored in DB must remain readable and annotated.
	ctx := t.Context()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := saveDocument(ctx, tx, modelFamily, "hist-retired-model", document{
		"amId": "hist-retired-model", "appId": "owner", "amName": "historical-model",
		"amVersion": "1.0", "amType": "app", "share": "N",
		"steps": []document{
			{"stepName": "start", "stepType": "startStep"},
			{"stepName": "old-step", "stepType": "retiredCloudStep"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	queried := call("POST", Prefix+"/query", "owner", `{"amId":"hist-retired-model"}`, "200")
	models := queried.objects("data")
	if len(models) != 1 {
		t.Fatalf("expected 1 historical model, got %d", len(models))
	}
	steps := models[0].objects("steps")
	if len(steps) != 2 {
		t.Fatalf("expected 2 steps, got %d", len(steps))
	}
	if steps[0]["retired"] != nil {
		t.Fatalf("active step marked retired: %#v", steps[0])
	}
	if steps[1]["retired"] != true || steps[1]["stepStatus"] != "retired" || steps[1].string("stepTypeLabel") != retiredStepTypeLabel {
		t.Fatalf("historical retired step not annotated: %#v", steps[1])
	}

	// Querying via versioned model API must also annotate retired steps.
	verOut := call("POST", AppModelVersionPrefix+"/queryVersion", "owner", `{"amId":"hist-retired-model","amVersion":"1.0"}`, "200")
	verData := objectField(verOut, "data")
	verSteps := verData.objects("steps")
	if len(verSteps) != 2 || verSteps[1]["retired"] != true || verSteps[1].string("stepTypeLabel") != retiredStepTypeLabel {
		t.Fatalf("versioned query did not annotate retired step: %#v", verData)
	}

	// Deploying an active historical template with a non-disabled retired step must fail cleanly.
	deployOut := call("POST", DeployPrefix+"/deployApp", "owner", `{
		"amId":"hist-retired-model","jobName":"deploy-retired","regions":"default","timeOut":"60"
	}`, "201")
	if !strings.Contains(deployOut.string("msg"), retiredStepTypeLabel) {
		t.Fatalf("expected retired label in deploy error, got %v", deployOut)
	}
}
