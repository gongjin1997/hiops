package model_test

import (
	"encoding/json"
	"hiops/internal/store"
	"net/http"
	"strings"
	"testing"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/model"
)

func validUpdateConfigRow() contract.Document {
	return contract.Document{"key": "region", "value": "  before ${region} after  ", "type": "string", "name": "地区", "pid": "existing-parameter"}
}
func TestModelUpdateConfigDeclaration(t *testing.T) {
	row := validUpdateConfigRow()
	step := contract.Document{"stepName": "更新部署配置", "stepType": "updateConfig", "configs": []contract.Document{row, row}}
	wire, err := json.Marshal(step)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := contract.DecodeDocument(wire)
	if err != nil {
		t.Fatal(err)
	}
	if err := model.ValidateStep(saved); err != nil {
		t.Fatal(err)
	}
	items, err := contract.ReadModelUpdateConfigItems(saved)
	if err != nil || len(items) != 2 || items[0] != items[1] || items[0].Value != row["value"] || items[0].PID != row["pid"] {
		t.Fatal("configuration rows lost order or value bytes", err)
	}
	for _, tc := range []struct {
		value    any
		expected string
	}{
		{contract.Document{"html": "<&>"}, `{"html":"<&>"}`}, {[]any{"word", true}, `["word",true]`}, {json.Number("2.50"), "2.50"}, {false, "false"},
	} {
		input := validUpdateConfigRow()
		input["value"] = tc.value
		items, err := contract.ReadModelUpdateConfigItems(contract.Document{"configs": []contract.Document{input}})
		if err != nil || items[0].Value != tc.expected {
			t.Fatalf("String DTO field did not preserve its compact representation: %v", err)
		}
	}
	for _, field := range []string{"key", "value", "type", "name", "pid"} {
		bad := validUpdateConfigRow()
		bad[field] = " "
		step["configs"] = []contract.Document{row, bad}
		err := model.ValidateStep(step)
		if err == nil || !strings.Contains(err.Error(), "2") || !strings.Contains(err.Error(), field) || strings.Contains(err.Error(), "before") {
			t.Fatalf("missing row or field diagnostic for %s: %v", field, err)
		}
	}
	for _, bad := range []any{nil, "text", contract.Document{}, []any{nil}, []any{9}} {
		step["configs"] = bad
		if err := model.ValidateStep(step); err == nil {
			t.Fatal("invalid configs accepted")
		}
	}
	step["configs"] = []any{}
	if err := model.ValidateStep(step); err != nil {
		t.Fatal("empty declared list", err)
	}
}
func TestModelUpdateConfigSaveContractPostgres(t *testing.T) {
	db := modelDB(t)
	mux := http.NewServeMux()
	registerModelMux(mux, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, mux)
	row := validUpdateConfigRow()
	step := contract.Document{"stepType": "updateConfig", "stepName": "配置变更", "configs": []contract.Document{row}}
	in := contract.Document{"amName": "保存配置步骤", "amVersion": "1", "amType": "app", "share": "N", "steps": []contract.Document{step}}
	submit := func(want string) contract.Document {
		t.Helper()
		data, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		return call("POST", contract.Prefix+"/save", "owner", string(data), want)
	}
	id := submit("200").String("data")
	if id == "" {
		t.Fatal("model save did not return its ID")
	}
	var value string
	if err := db.QueryRow("SELECT payload #>> '{steps,0,configs,0,value}' FROM "+store.LegacyTablePrefix+"deployment_doc WHERE family=$1 AND id=$2", contract.ModelFamily, id).Scan(&value); err != nil || value != row["value"] {
		t.Fatal("saved value with parameter lost", err)
	}
	in["amId"] = id
	delete(row, "pid")
	bad := submit("201")
	if !strings.Contains(bad.String("msg"), "pid") {
		t.Fatal("missing ID diagnostic", bad.String("msg"))
	}
	if err := db.QueryRow("SELECT payload #>> '{steps,0,configs,0,pid}' FROM "+store.LegacyTablePrefix+"deployment_doc WHERE family=$1 AND id=$2", contract.ModelFamily, id).Scan(&value); err != nil || value != "existing-parameter" {
		t.Fatal("rejected edit changed the saved record", err)
	}
}
