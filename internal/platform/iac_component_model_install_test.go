package platform

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"liveops/internal/legacyappmodel"
	"liveops/internal/nodeprovision"
)

func TestModelInstallUsesExactOriginActionAndDedicatedTarget(t *testing.T) {
	for _, action := range []string{
		legacyappmodel.DeployPrefix + "/deployApp",
		legacyappmodel.GroupPrefix + "/deploy",
		legacyappmodel.IACJobPrefix + "/template/deploy",
		engineeringAPI + "/start/deploy/single",
		engineeringAPI + "/start/start/batch",
		engineeringAPI + "/start/test/single",
	} {
		order := legacyappmodel.IACInstallOrder{Action: action, ModelJob: "job", ModelTask: "task"}
		if !validIACInstallOrigin(order, legacyappmodel.ModelInstallIDPrefix+"fixture") ||
			validIACInstallOrigin(order, legacyappmodel.IACInstallMinionIDPrefix+"fixture") {
			t.Errorf("origin %q did not require its dedicated target", action)
		}
	}
	for _, action := range []string{
		"",
		legacyappmodel.DeployPrefix + "/deployApp/",
		legacyappmodel.IACJobPrefix + "/create",
		engineeringAPI + "/start/upgrade/batch",
		engineeringAPI + "/start/deploy/other",
		engineeringAPI + "/start/deploy/single/extra",
	} {
		if validModelIACInstallAction(action) {
			t.Errorf("unexpected origin accepted: %q", action)
		}
	}
	order := legacyappmodel.IACInstallOrder{Action: legacyappmodel.DeployPrefix + "/deployApp", ModelJob: "job"}
	if validIACInstallOrigin(order, legacyappmodel.ModelInstallIDPrefix+"fixture") ||
		validIACInstallOrigin(legacyappmodel.IACInstallOrder{}, legacyappmodel.ModelInstallIDPrefix+"fixture") ||
		!isIACInstallProvision(legacyappmodel.ModelInstallIDPrefix+"fixture") {
		t.Fatal("incomplete model origin could fall back to ordinary IaC authorization")
	}
}

func TestModelInstallPlatformClaimDeniesUnboundJobPostgres(t *testing.T) {
	s, handler := projectionServer(t, Options{})
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	admin := loginProjectionUser(t, handler, "admin")
	environment := createProjectionEnvironment(t, handler, admin, "Model install claim fixture")
	scope, err := s.legacyEnvironment(ctx, environment)
	if err != nil {
		t.Fatal(err)
	}
	owner := grantProjectionUser(t, handler, admin, environment, "model-install-actor", "admin")
	operator := grantProjectionUser(t, handler, admin, environment, "model-install-operator", "operator")
	const node, name, address, master = "model-install-bound-node", "fixture-host", "192.0.2.30", "192.0.2.40"
	const token = "model-install-platform-fixture-node-token"
	digest := strings.Repeat("a", 64)
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO nodes(id,project_id,name,environment,address,token_hash)
 VALUES($1,$2,$3,'staging',$4,$5)`, node, environment, name, address, releaseHash([]byte(token))); err != nil {
		t.Fatal(err)
	}
	if _, err := scope.db.ExecContext(ctx, `INSERT INTO liveops_master_configs(endpoint,address,username,secret,properties,creator,updater)
 VALUES('https://192.0.2.40',$1,'fixture','fixture'::bytea,'{}','fixture','fixture')`, master); err != nil {
		t.Fatal(err)
	}
	postAgent := func(path, input string) portalInput {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(input)).WithContext(ctx)
		r.Header.Set("X-Node-ID", node)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		var reply portalInput
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &reply) != nil {
			t.Fatalf("node API %s: HTTP %d, %s", path, w.Code, w.Body)
		}
		return reply
	}
	postAgent(nodeprovision.CandidatePath, `{"version":"1.0.0","sha256":"`+digest+`"}`)
	var databaseNow time.Time
	if err := scope.db.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&databaseNow); err != nil {
		t.Fatal(err)
	}
	order := legacyappmodel.IACInstallOrder{Project: environment, App: environment, Actor: owner.ID,
		MasterIP: master, Deadline: databaseNow.Add(time.Minute), Action: legacyappmodel.DeployPrefix + "/deployApp",
		ModelJob: "fixture-model-root", ModelTask: "fixture-model-child"}
	backend := scope.server.iacInstallMinionBackend()
	authorize := func(app, actor, action string, expected bool) {
		t.Helper()
		tx, err := scope.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		allowed, err := backend.AuthorizeModel(ctx, tx, environment, app, actor, action)
		if err != nil || allowed != expected {
			t.Fatalf("model origin permission: got %t, want %t: %v", allowed, expected, err)
		}
	}
	authorize(environment, owner.ID, order.Action, true)
	authorize(environment, operator.ID, order.Action, false)
	authorize("foreign-app", owner.ID, order.Action, false)
	authorize(environment, owner.ID, legacyappmodel.IACJobPrefix+"/create", false)

	// The model callback works on a stored actor. The HTTP callback requires a
	// real session even if its caller labels itself an administrator.
	withoutSession, err := scope.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	ordinary := legacyappmodel.IACInstallOrder{Project: environment, App: environment, Actor: owner.ID,
		MasterIP: master, Deadline: order.Deadline}
	request := httptest.NewRequest(http.MethodPost, legacyappmodel.IACJobPrefix+"/create", nil)
	request.Header.Set("LiveOps-Role", "admin")
	_, err = backend.Admit(request, withoutSession, ordinary, []legacyappmodel.IACInstallTarget{{
		ID: legacyappmodel.IACInstallMinionIDPrefix + "no-session", Name: name, Address: address,
	}})
	_ = withoutSession.Rollback()
	var rejected legacyappmodel.IACInstallRejection
	if !errors.As(err, &rejected) {
		t.Fatalf("ordinary admission without a session: %v", err)
	}

	for _, missing := range []string{"modelAction", "modelJob", "modelTask", "private-work", "expired"} {
		t.Run(missing, func(t *testing.T) {
			targetID := legacyappmodel.ModelInstallIDPrefix + missing
			parentID := "iac-model-parent-" + missing
			target := legacyappmodel.IACInstallTarget{ID: targetID, Name: name, Address: address}
			enqueue := func(tx *sql.Tx) {
				t.Helper()
				bind, err := backend.AdmitModel(ctx, tx, order, []legacyappmodel.IACInstallTarget{target})
				if err != nil || bind.Master == "" || bind.Assets[targetID] != "" {
					t.Fatalf("stored-model admission: %+v %v", bind, err)
				}
				parent := portalInput{"id": parentID, "appid": environment, "project": environment, "createdBy": owner.ID,
					"masterIp": master, "masterBinding": bind.Master, "deadline": order.Deadline.UTC().Format(time.RFC3339Nano),
					"executor": legacyappmodel.IACInstallMinionExecutor, "modelAction": order.Action,
					"modelJob": order.ModelJob, "modelTask": order.ModelTask}
				delete(parent, missing)
				if missing == "expired" {
					parent["deadline"] = databaseNow.Add(-time.Second).UTC().Format(time.RFC3339Nano)
				}
				child := portalInput{"id": targetID, "parentJobId": parentID, "appid": environment, "project": environment,
					"type": "installMinion", "status": "running", "host": name, "hostIp": address, "assetId": ""}
				for kind, doc := range map[string]portalInput{"iac_job_t": parent, "iac_sub_job_t": child} {
					raw, err := json.Marshal(doc)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := tx.ExecContext(ctx, "INSERT INTO liveops_deployment_doc(family,id,payload) VALUES($1,$2,$3)",
						kind, doc["id"], raw); err != nil {
						t.Fatal(err)
					}
				}
			}
			tx, err := scope.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			enqueue(tx)
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			if missing == "private-work" {
				// The supervisor starts with a native queue claim. Contention on
				// this environment's model writer lock must roll it back.
				writer, err := scope.db.BeginTx(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer writer.Rollback()
				if _, err := writer.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended(current_schema() || ':liveops-appmodel',0))"); err != nil {
					t.Fatal(err)
				}
				if result := postAgent(nodeprovision.ClaimPath, ""); result["work"] != nil {
					t.Fatal("supervisor leased a model target while its graph was locked")
				}
				var queued bool
				if err := s.DB.QueryRowContext(ctx, `SELECT status='queued' AND lease_hash IS NULL
 FROM relay_node_agent_installs WHERE id=$1`, targetID).Scan(&queued); err != nil || !queued {
					t.Fatalf("busy graph did not leave an unleased queued task: %t %v", queued, err)
				}
				if err := writer.Rollback(); err != nil {
					t.Fatal(err)
				}
			}
			if result := postAgent(nodeprovision.ClaimPath, ""); result["work"] != nil {
				t.Fatal("unbound model target obtained a native installation lease")
			}
			expected := "failed"
			if missing == "expired" {
				expected = "expired"
			}
			var state string
			if err := s.DB.QueryRowContext(ctx, `SELECT status FROM relay_node_agent_installs WHERE id=$1
 AND project_id=$2 AND actor=$3 AND role='agent' AND action='install'`, targetID, environment, owner.ID).Scan(&state); err != nil ||
				state != expected {
				t.Fatalf("unbound model work did not settle as %q: %q %v", expected, state, err)
			}
		})
	}
}
