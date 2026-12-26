package artifact_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/delivery/artifact"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

func TestArtifactRuleMissingRulesetReturnsG05Field422Postgres(t *testing.T) {
	db := testkit.Postgres(t)
	if _, err := db.Exec(artifact.RulesSchema + artifact.UnifiedArtifactRulesSchema + store.EnvTableRenamesDDL); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	svc := artifact.UnifiedArtifactRulesService{
		ProjectAuth: func(_ http.ResponseWriter, _ *http.Request, _ string) (httpx.Actor, bool) {
			return httpx.Actor{ID: "operator-1", Username: "operator"}, true
		},
		EnvDB: func(_ context.Context, _ string) (*sql.DB, func(), error) {
			return db, func() {}, nil
		},
	}
	mux.HandleFunc("POST /api/v1/environments/{project}/artifact-rulesets", svc.CreateRuleset)
	mux.HandleFunc("POST /api/v1/environments/{project}/artifact-rules", svc.CreateRule)
	mux.HandleFunc("PUT /api/v1/environments/{project}/artifact-rules/{id}", svc.UpdateRule)

	send := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}

	// 1. Create a valid ruleset and a valid rule first.
	rsW := send(http.MethodPost, "/api/v1/environments/main/artifact-rulesets", `{"name":"rs-valid","description":"ok"}`)
	if rsW.Code != http.StatusCreated {
		t.Fatalf("create ruleset status=%d body=%s", rsW.Code, rsW.Body.String())
	}
	var rs struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rsW.Body.Bytes(), &rs); err != nil || rs.ID == "" {
		t.Fatalf("decode ruleset: %v (%s)", err, rsW.Body.String())
	}

	ruleW := send(http.MethodPost, "/api/v1/environments/main/artifact-rules", `{"rulesetId":"`+rs.ID+`","name":"rule-a","nameCn":"规则A","storageRule":"pkg/{version}"}`)
	if ruleW.Code != http.StatusCreated {
		t.Fatalf("create rule status=%d body=%s", ruleW.Code, ruleW.Body.String())
	}
	var rule struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(ruleW.Body.Bytes(), &rule); err != nil || rule.ID == "" {
		t.Fatalf("decode rule: %v (%s)", err, ruleW.Body.String())
	}

	assertRuleset422 := func(t *testing.T, w *httptest.ResponseRecorder) {
		t.Helper()
		if w.Code != http.StatusUnprocessableEntity {
			t.Fatalf("status=%d want 422 body=%s", w.Code, w.Body.String())
		}
		var env struct {
			Error struct {
				Code    string `json:"code"`
				Details struct {
					Fields []httpx.FieldError `json:"fields"`
				} `json:"details"`
			} `json:"error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatalf("invalid error JSON: %v (%s)", err, w.Body.String())
		}
		if env.Error.Code != httpx.ErrCodeValidationFailed || len(env.Error.Details.Fields) != 1 || env.Error.Details.Fields[0].Field != "rulesetId" {
			t.Fatalf("unexpected 422 envelope: %s", w.Body.String())
		}
	}

	// 2. POST with non-existent rulesetId -> 422 VALIDATION_FAILED on rulesetId (NOT 400).
	assertRuleset422(t, send(http.MethodPost, "/api/v1/environments/main/artifact-rules",
		`{"rulesetId":"rs-missing","name":"rule-b","nameCn":"规则B","storageRule":"pkg/{version}"}`))

	// 3. PUT with non-existent rulesetId -> 422 VALIDATION_FAILED on rulesetId (NOT 400).
	assertRuleset422(t, send(http.MethodPut, "/api/v1/environments/main/artifact-rules/"+rule.ID,
		`{"rulesetId":"rs-missing","name":"rule-a","nameCn":"规则A","storageRule":"pkg/{version}"}`))

	// 4. Malformed JSON still returns 400.
	badW := send(http.MethodPost, "/api/v1/environments/main/artifact-rules", `{"rulesetId":`)
	if badW.Code != http.StatusBadRequest {
		t.Fatalf("malformed JSON status=%d want 400", badW.Code)
	}
}
