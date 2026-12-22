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
