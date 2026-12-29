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
func TestJSONFieldPresenceAndPartialValues(t *testing.T) {
	const input = `{"enabled":false,"empty":[],"bad":[1,"x",3],"null":null,"twice":1,"twice":2}`
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(input))
	w := httptest.NewRecorder()
	body, ok := httpx.ReadJSONObject(w, req, 1024, false)
	if !ok {
		t.Fatal("expected object")
	}
	if v, ok := httpx.JSONField[*bool](body, "enabled", "布尔值"); !ok || v == nil || *v {
		t.Fatal("false lost")
	}
	if v, ok := httpx.JSONField[[]int](body, "empty", "整数数组"); !ok || v == nil || len(v) != 0 {
		t.Fatal("empty array lost")
	}
	for _, key := range []string{"missing", "null"} {
		if v, ok := httpx.JSONField[int](body, key, "整数"); ok || v != 0 || body.Bad(key) {
			t.Fatalf("unexpected value: %s", key)
		}
	}
	if v, ok := httpx.JSONField[[]int](body, "bad", "整数数组"); ok || v != nil || !body.Bad("bad") {
		t.Fatal("retained partial result")
	}
	if v, ok := httpx.JSONField[int](body, "twice", "整数"); ok || v != 0 || !body.Bad("twice") {
		t.Fatal("accepted duplicate")
	}
	if len(body.Errors.List()) != 2 || body.OK(w) || w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unexpected errors: %v", body.Errors.List())
	}
}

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

func TestJSONMembersRequiresSingleObject(t *testing.T) {
	for _, raw := range []string{`{}{}`, `{}null`, `{"a":1}x`, "{}\u00a0", `[]`, `null`, `{"a":1`} {
		if _, _, ok := httpx.JSONMembers([]byte(raw)); ok {
			t.Errorf("应拒绝 %q", raw)
		}
	}
	raw, dup, ok := httpx.JSONMembers([]byte(" \n" + `{"first":1,"first":2,"first":3,"other":null}` + "\t\r\n"))
	if !ok || len(raw) != 2 || len(dup) != 1 || !dup["first"] || string(raw["first"]) != "1" || !httpx.JSONNull(raw["other"]) {
		t.Fatalf("成员或重复键错误: %s %v", raw, dup)
	}
}
