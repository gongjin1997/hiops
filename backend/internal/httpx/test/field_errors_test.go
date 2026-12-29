package httpx_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/httpx"
)

func TestFieldErrorsCollectorAndFailFields(t *testing.T) {
	var errs httpx.FieldErrors
	if errs.Any() {
		t.Fatal("empty collector should report Any() == false")
	}
	errs.Add("name", "名称不能为空")
	errs.Add("steps[2].timeout", "超时时间必须在 1 到 86400 秒之间")
	if !errs.Any() {
		t.Fatal("collector should report Any() == true after Add")
	}
	if len(errs.List()) != 2 {
		t.Fatalf("expected 2 field errors, got %d", len(errs.List()))
	}
	as, ok := httpx.AsFieldErrors(&errs)
	if !ok || len(as.List()) != 2 {
		t.Fatalf("AsFieldErrors failed: ok=%v", ok)
	}

	rec := httptest.NewRecorder()
	httpx.FailFields(rec, errs.List())
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422, got %d", rec.Code)
	}
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Details struct {
				Fields []httpx.FieldError `json:"fields"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if env.Error.Code != httpx.ErrCodeValidationFailed {
		t.Fatalf("expected code %q, got %q", httpx.ErrCodeValidationFailed, env.Error.Code)
	}
	if len(env.Error.Details.Fields) != 2 {
		t.Fatalf("expected 2 fields in details.fields, got %+v", env.Error.Details.Fields)
	}
	if env.Error.Details.Fields[0].Field != "name" || env.Error.Details.Fields[1].Field != "steps[2].timeout" {
		t.Fatalf("unexpected field paths: %+v", env.Error.Details.Fields)
	}
}

// A-23: one strict decoder for requests and files.
func TestStrictJSONRejectsUnknownFieldsAndTrailingContent(t *testing.T) {
	type in struct {
		Name string `json:"name"`
	}
	var v in
	if err := httpx.StrictJSON(strings.NewReader(`{"name":"a"}`), &v); err != nil || v.Name != "a" {
		t.Fatalf("plain value: %v %+v", err, v)
	}
	if err := httpx.StrictJSON(strings.NewReader(`{"name":"a","extra":1}`), &v); err == nil || errors.Is(err, httpx.ErrTrailingJSON) {
		t.Fatalf("unknown field: %v", err)
	}
	if err := httpx.StrictJSON(strings.NewReader(`{"name":"a"} {}`), &v); !errors.Is(err, httpx.ErrTrailingJSON) {
		t.Fatalf("trailing value: %v", err)
	}
	if err := httpx.StrictJSON(strings.NewReader(`{"name":"a"}  `), &v); err != nil {
		t.Fatalf("trailing space: %v", err)
	}
}

func TestReleaseFields(t *testing.T) {
	var f httpx.FieldErrors
	if f.ReleaseError() != nil || f.CollectRelease("spec.", nil) != nil {
		t.Fatal("empty validation returned error")
	}
	for _, err := range []error{httpx.ReleaseConflict("状态有变化"), errors.New("db"), &httpx.ReleaseError{Status: 422, Code: httpx.ErrCodeProductionConfirmRequired, Message: "需要确认"}, &httpx.ReleaseError{Status: 422, Code: httpx.ErrCodeValidationFailed, Message: "未指定字段"}} {
		if got := f.CollectRelease("spec.", err); got != err || f.Any() {
			t.Fatalf("unexpected conversion: %v", got)
		}
	}
	for _, key := range []string{"configVersionId", "nodeIds"} {
		if err := f.CollectRelease("spec.steps[0].release.", httpx.ReleaseField(key, "  必填  ")); err != nil {
			t.Fatal(err)
		}
	}
	r := httptest.NewRecorder()
	httpx.RespondReleaseError(r, f.ReleaseError())
	want := httptest.NewRecorder()
	httpx.FailFields(want, []httpx.FieldError{{Field: "spec.steps[0].release.configVersionId", Message: "必填"}, {Field: "spec.steps[0].release.nodeIds", Message: "必填"}})
	if r.Code != 422 || r.Body.String() != want.Body.String() {
		t.Fatalf("release validation changed HTTP response: %s vs %s", r.Body.String(), want.Body.String())
	}
}
