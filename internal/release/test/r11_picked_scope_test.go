package release_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"hiops/internal/httpx"
	"hiops/internal/release"
	"hiops/internal/testkit"
)

func TestReleaseR11DecodeAndInvalidNodeIDsZeroWriteOffline(t *testing.T) {
	mux := http.NewServeMux()
	svc := &release.Service{
		ProjectAuth: func(w http.ResponseWriter, r *http.Request, minRole string) (httpx.Actor, bool) {
			return httpx.Actor{ID: "synthetic-admin", Username: "admin"}, true
		},
		RecordAgentInventory: func(w http.ResponseWriter, r *http.Request) {},
	}
	svc.RegisterRoutes(mux)

	for _, action := range []string{"retry", "rollback"} {
		path := "/api/v1/environments/main/releases/rel-1/" + action
		bad400 := []struct {
			name string
			body string
		}{
			{"malformedJSON", `{"nodeIds":["n1"`},
			{"unknownField", `{"node_ids":["n1"]}`},
			{"extraUnknownField", `{"nodeIds":["n1"],"extra":true}`},
			{"wrongNodeIdsType", `{"nodeIds":"n1"}`},
			{"wrongNodeIdsElemType", `{"nodeIds":[123]}`},
			{"wrongConfirmType", `{"confirmEnvironment":123}`},
			{"topLevelNull", `null`},
			{"topLevelArray", `["n1"]`},
			{"trailingJSON", `{}{}`},
			{"oversizedBody", `{"confirmEnvironment":"` + strings.Repeat("a", 300<<10) + `"}`},
		}
		for _, tc := range bad400 {
			t.Run(action+"/"+tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(tc.body))
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)
				if rec.Code != http.StatusBadRequest {
					t.Fatalf("%s %s HTTP %d, want 400: %s", action, tc.name, rec.Code, rec.Body.String())
				}
			})
		}

		tooMany := make([]string, release.MaxReleaseNodes+1)
		for i := range tooMany {
			tooMany[i] = "node-" + strconv.Itoa(i)
		}
		tooManyBody, _ := json.Marshal(map[string]any{"nodeIds": tooMany})

		bad422 := []struct {
			name string
			body string
		}{
			{"explicitEmptyArray", `{"nodeIds":[]}`},
			{"explicitNull", `{"nodeIds":null}`},
			{"explicitCaseVariantEmpty", `{"NODEIDS":[]}`},
			{"explicitCaseVariantNull", `{"NODEIDS":null}`},
			{"singleEmptyString", `{"nodeIds":[""]}`},
			{"onlyWhitespace", `{"nodeIds":["   ","\t"]}`},
			{"mixedValidAndBlank", `{"nodeIds":["n1","  "]}`},
			{"controlCharNodeID", `{"nodeIds":["n1","bad\u0001id"]}`},
			{"tooManyNodes", string(tooManyBody)},
		}
		for _, tc := range bad422 {
			t.Run(action+"/"+tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(tc.body))
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)
				code, fields := decodeG05Envelope(t, rec, http.StatusUnprocessableEntity)
				if code != httpx.ErrCodeValidationFailed {
					t.Fatalf("code = %q, want %q", code, httpx.ErrCodeValidationFailed)
				}
				if _, ok := fields["nodeIds"]; !ok {
					t.Fatalf("missing nodeIds field error in %v (body=%s)", fields, rec.Body.String())
				}
			})
		}
	}
}

func TestReleaseR11PickedScopeRetryAndRollbackPostgres(t *testing.T) {
	srv, ts, client, doJSON, _ := newP606Harness(t)

	doRaw := func(method, path string, rawBody []byte, headers map[string]string) (*http.Response, []byte) {
		t.Helper()
		var reader io.Reader
		if rawBody != nil {
			reader = bytes.NewReader(rawBody)
		}
		req, err := http.NewRequest(method, ts.URL+path, reader)
		if err != nil {
			t.Fatal(err)
		}
		if rawBody != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		testkit.AttachCSRF(client, req)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		return resp, raw
	}

	type dbCounts struct {
		releases int
		tasks    int
		events   int
		audits   int
	}
	snapshotCounts := func(tb testing.TB) dbCounts {
		tb.Helper()
		var c dbCounts
		if err := srv.DB.QueryRow(`SELECT
			(SELECT count(*) FROM release_records),
			(SELECT count(*) FROM release_tasks),
			(SELECT count(*) FROM release_events),
			(SELECT count(*) FROM audit_env_events)`).Scan(&c.releases, &c.tasks, &c.events, &c.audits); err != nil {
			tb.Fatal(err)
		}
		return c
	}

	type nodeCred struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		Token string `json:"token"`
	}
	nodes := make([]nodeCred, 4)
	for i := range nodes {
		name := "r11-node-" + strconv.Itoa(i+1)
		resp, raw := doJSON(http.MethodPost, "/api/v1/environments/main/nodes", map[string]any{
			"name":        name,
			"environment": "staging",
			"address":     "192.0.2." + strconv.Itoa(110+i),
		}, nil)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("register %s failed: %d %s", name, resp.StatusCode, string(raw))
		}
		if err := json.Unmarshal(raw, &nodes[i]); err != nil {
			t.Fatal(err)
		}
	}
	// NormalizeReleaseInput sorts NodeIDs lexicographically before inserting release_tasks,
	// so sorting nodes by ID guarantees nodes[0..3] match exact queue_seq order (1..4) every run.
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].ID < nodes[j].ID })
	allNodeIDs := []string{nodes[0].ID, nodes[1].ID, nodes[2].ID, nodes[3].ID}

	artV1 := uploadTestArtifact(t, ts, client, "main", "r11-pkg", "1.0.0", "r11-1.0.0.tar.gz", []byte("r11-payload-v1"))
	artV2 := uploadTestArtifact(t, ts, client, "main", "r11-pkg", "2.0.0", "r11-2.0.0.tar.gz", []byte("r11-payload-v2"))
	var cfgV1, cfgV2 struct {
		VersionID string `json:"versionId"`
	}
	for _, tc := range []struct {
		name, content string
		dst           *struct {
			VersionID string `json:"versionId"`
		}
	}{
		{"r11-cfg-v1", "VER=1\n", &cfgV1},
		{"r11-cfg-v2", "VER=2\n", &cfgV2},
	} {
		resp, raw := doJSON(http.MethodPost, "/api/v1/environments/main/configs", map[string]any{
			"name":        tc.name,
			"environment": "staging",
			"content":     tc.content,
		}, nil)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("create config %s failed: %d %s", tc.name, resp.StatusCode, string(raw))
		}
		if err := json.Unmarshal(raw, tc.dst); err != nil {
			t.Fatal(err)
		}
	}

	createRelease := func(key, appName, artID, cfgID string, nodeIDs []string) release.ReleaseRecord {
		t.Helper()
		resp, raw := doJSON(http.MethodPost, "/api/v1/environments/main/releases", map[string]any{
			"name":            "R11-" + key,
			"application":     appName,
			"environment":     "staging",
			"artifactId":      artID,
			"configVersionId": cfgID,
			"nodeIds":         nodeIDs,
		}, map[string]string{"Idempotency-Key": key})
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("create release %s failed: %d %s", key, resp.StatusCode, string(raw))
		}
		var rec release.ReleaseRecord
		if err := json.Unmarshal(raw, &rec); err != nil {
			t.Fatal(err)
		}
		return rec
	}

	taskNodeIDs := func(rec release.ReleaseRecord) []string {
		out := make([]string, 0, len(rec.Nodes))
		for _, n := range rec.Nodes {
			out = append(out, n.NodeID)
		}
		return out
	}

	completeRelease := func(nodeIdx []int, statuses []string) {
		t.Helper()
		for pos, idx := range nodeIdx {
			w := agentClaim(t, ts, nodes[idx].ID, nodes[idx].Token)
			if w == nil {
				t.Fatalf("node %d did not claim expected task", idx)
			}
			prog := 100
			if statuses[pos] == "failed" {
				prog = 30
			}
			agentReport(t, ts, nodes[idx].ID, nodes[idx].Token, w.TaskID, w.LeaseToken, statuses[pos], prog, "status-"+statuses[pos])
		}
	}

	// =========================================================================
	// Part 1: Retry picked scope must NEVER expand to trailing unpicked nodes
	// =========================================================================

	// 1a. All 4 nodes fail in strict queue_seq order (0, 1, 2, 3).
	// Verify first node ONLY, middle node ONLY, and non-contiguous subset [0, 2] on independent failed releases.
	for _, tc := range []struct {
		name     string
		appName  string
		pickIdxs []int
	}{
		{"retryFirstNodeOnly", "r11-retry-first", []int{0}},
		{"retryMiddleNodeOnly", "r11-retry-mid", []int{1}},
		{"retryNonContiguous", "r11-retry-noncontig", []int{0, 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := createRelease("src-"+tc.name, tc.appName, artV1, cfgV1.VersionID, allNodeIDs)
			completeRelease([]int{0, 1, 2, 3}, []string{"failed", "failed", "failed", "failed"})

			wantIDs := make([]string, len(tc.pickIdxs))
			for i, idx := range tc.pickIdxs {
				wantIDs[i] = nodes[idx].ID
			}
			resp, raw := doJSON(http.MethodPost, "/api/v1/environments/main/releases/"+src.ID+"/retry",
				map[string]any{"nodeIds": wantIDs},
				map[string]string{"Idempotency-Key": "idem-" + tc.name})
			if resp.StatusCode != http.StatusCreated {
				t.Fatalf("%s retry status=%d want 201: %s", tc.name, resp.StatusCode, string(raw))
			}
			var retried release.ReleaseRecord
			if err := json.Unmarshal(raw, &retried); err != nil {
				t.Fatal(err)
			}
			gotIDs := taskNodeIDs(retried)
			if !slices.Equal(gotIDs, wantIDs) {
				t.Fatalf("%s expanded/changed scope: got %v, want %v", tc.name, gotIDs, wantIDs)
			}

			// Idempotent replay with reversed node order returns 200 and same release ID.
			rev := slices.Clone(wantIDs)
			slices.Reverse(rev)
			before := snapshotCounts(t)
			repResp, repRaw := doJSON(http.MethodPost, "/api/v1/environments/main/releases/"+src.ID+"/retry",
				map[string]any{"nodeIds": rev},
				map[string]string{"Idempotency-Key": "idem-" + tc.name})
			if repResp.StatusCode != http.StatusOK {
				t.Fatalf("%s idempotent replay status=%d want 200: %s", tc.name, repResp.StatusCode, string(repRaw))
			}
			var replayed release.ReleaseRecord
			_ = json.Unmarshal(repRaw, &replayed)
			if replayed.ID != retried.ID {
				t.Fatalf("%s replay ID=%s want %s", tc.name, replayed.ID, retried.ID)
			}

			// Conflicting subset (omitted nodeIds -> full scope) with same Idempotency-Key -> 409, zero writes.
			confResp, _ := doJSON(http.MethodPost, "/api/v1/environments/main/releases/"+src.ID+"/retry",
				map[string]any{},
				map[string]string{"Idempotency-Key": "idem-" + tc.name})
			if confResp.StatusCode != http.StatusConflict {
				t.Fatalf("%s conflicting idempotency status=%d want 409", tc.name, confResp.StatusCode)
			}
			if after := snapshotCounts(t); after != before {
				t.Fatalf("%s conflict/replay mutated DB: before=%+v after=%+v", tc.name, before, after)
			}

			// Clean up queued retry tasks so subsequent subtests on the same nodes stay clean.
			cResp, _ := doJSON(http.MethodPost, "/api/v1/environments/main/releases/"+retried.ID+"/cancel", nil, nil)
			if cResp.StatusCode != http.StatusOK {
				t.Fatalf("cancel %s retry failed: %d", tc.name, cResp.StatusCode)
			}
		})
	}

	// 1b. Only ineligible FIRST node picked on retry (node-1 succeeded, node-2 & node-3 failed):
	// MUST return 409 naming node-1, MUST NOT retry node-2 or node-3, and MUST leave zero DB writes.
	relMixed := createRelease("src-retry-mixed", "r11-retry-mixed", artV1, cfgV1.VersionID, allNodeIDs)
	completeRelease([]int{0, 1, 2, 3}, []string{"succeeded", "failed", "failed", "succeeded"})

	beforeInelig := snapshotCounts(t)
	ineligResp, ineligRaw := doJSON(http.MethodPost, "/api/v1/environments/main/releases/"+relMixed.ID+"/retry",
		map[string]any{"nodeIds": []string{nodes[0].ID}},
		map[string]string{"Idempotency-Key": "idem-inelig-first"})
	if ineligResp.StatusCode != http.StatusConflict {
		t.Fatalf("only ineligible first node retry status=%d want 409: %s", ineligResp.StatusCode, string(ineligRaw))
	}
	if !strings.Contains(string(ineligRaw), nodes[0].Name+"（该节点没有失败或取消）") {
		t.Fatalf("ineligible first node 409 should explain skipped node %s, got: %s", nodes[0].Name, string(ineligRaw))
	}
	if after := snapshotCounts(t); after != beforeInelig {
		t.Fatalf("ineligible retry wrote DB rows: before=%+v after=%+v", beforeInelig, after)
	}

	// 1c. Invalid payloads & foreign nodeIds & direct Go blank args -> rejected with ZERO DB writes,
	// and Idempotency-Key remains unused afterwards.
	for _, tc := range []struct {
		name     string
		raw      []byte
		wantCode int
	}{
		{"malformedJSON", []byte(`{"nodeIds":["` + nodes[1].ID + `"`), http.StatusBadRequest},
		{"unknownField", []byte(`{"nodeIds":["` + nodes[1].ID + `"],"extra":1}`), http.StatusBadRequest},
		{"wrongType", []byte(`{"nodeIds":"` + nodes[1].ID + `"}`), http.StatusBadRequest},
		{"explicitEmpty", []byte(`{"nodeIds":[]}`), http.StatusUnprocessableEntity},
		{"explicitNull", []byte(`{"nodeIds":null}`), http.StatusUnprocessableEntity},
		{"blankOnly", []byte(`{"nodeIds":["   "]}`), http.StatusUnprocessableEntity},
		{"validPlusBlank", []byte(`{"nodeIds":["` + nodes[1].ID + `"," "]}`), http.StatusUnprocessableEntity},
		{"foreignNodeID", []byte(`{"nodeIds":["` + nodes[1].ID + `","foreign-node-id"]}`), http.StatusUnprocessableEntity},
	} {
		before := snapshotCounts(t)
		resp, raw := doRaw(http.MethodPost, "/api/v1/environments/main/releases/"+relMixed.ID+"/retry", tc.raw,
			map[string]string{"Idempotency-Key": "idem-reusable-after-reject"})
		if resp.StatusCode != tc.wantCode {
			t.Fatalf("invalid retry %s status=%d want %d: %s", tc.name, resp.StatusCode, tc.wantCode, string(raw))
		}
		if after := snapshotCounts(t); after != before {
			t.Fatalf("invalid retry %s wrote DB rows: before=%+v after=%+v", tc.name, before, after)
		}
	}
	// Direct Go DeriveReleaseTransaction with whitespace must ALSO reject with 422 and zero writes.
	beforeGo := snapshotCounts(t)
	_, _, goErr := srv.ReleaseService().DeriveReleaseTransaction(t.Context(), "main", relMixed.ID, "initial-admin", "retry", "idem-go-blank", "  ")
	var relErr *httpx.ReleaseError
	if !errors.As(goErr, &relErr) || relErr.Status != http.StatusUnprocessableEntity {
		t.Fatalf("direct Go blank nodeIds err=%v want 422", goErr)
	}
	if after := snapshotCounts(t); after != beforeGo {
		t.Fatalf("direct Go blank nodeIds wrote DB rows: before=%+v after=%+v", beforeGo, after)
	}

	// 1d. Mixed picked [node-1(succeeded), node-2(failed)] -> retries ONLY node-2, records skip event for node-1,
	// leaves node-3 untouched, and can reuse the previously rejected Idempotency-Key!
	mixResp, mixRaw := doJSON(http.MethodPost, "/api/v1/environments/main/releases/"+relMixed.ID+"/retry",
		map[string]any{"nodeIds": []string{nodes[0].ID, nodes[1].ID}},
		map[string]string{"Idempotency-Key": "idem-reusable-after-reject"})
	if mixResp.StatusCode != http.StatusCreated {
		t.Fatalf("mixed picked retry status=%d want 201: %s", mixResp.StatusCode, string(mixRaw))
	}
	var mixRetried release.ReleaseRecord
	if err := json.Unmarshal(mixRaw, &mixRetried); err != nil {
		t.Fatal(err)
	}
	if got := taskNodeIDs(mixRetried); !slices.Equal(got, []string{nodes[1].ID}) {
		t.Fatalf("mixed picked retry targeted %v, want [%s]", got, nodes[1].ID)
	}
	foundSkipEvent := false
	for _, ev := range mixRetried.Events {
		if ev.Kind == "release.targets_skipped" && strings.Contains(ev.Message, nodes[0].Name+"（该节点没有失败或取消）") {
			foundSkipEvent = true
		}
	}
	if !foundSkipEvent {
		t.Fatalf("expected release.targets_skipped naming node-1, got events=%+v", mixRetried.Events)
	}

	// 1e. Legacy empty-body retry (no JSON body at all!) still works and acts on remaining eligible node-3 only
	// (skipping node-2 which now has a newer queued retry).
	legacyResp, legacyRaw := doRaw(http.MethodPost, "/api/v1/environments/main/releases/"+relMixed.ID+"/retry", nil,
		map[string]string{"Idempotency-Key": "idem-legacy-empty-body"})
	if legacyResp.StatusCode != http.StatusCreated {
		t.Fatalf("legacy empty-body retry status=%d want 201: %s", legacyResp.StatusCode, string(legacyRaw))
	}
	var legacyRetried release.ReleaseRecord
	_ = json.Unmarshal(legacyRaw, &legacyRetried)
	if got := taskNodeIDs(legacyRetried); !slices.Equal(got, []string{nodes[2].ID}) {
		t.Fatalf("legacy empty-body retry targeted %v, want [%s]", got, nodes[2].ID)
	}
	// Cancel queued retries so nodes are idle for rollback tests.
	for _, rid := range []string{mixRetried.ID, legacyRetried.ID} {
		doJSON(http.MethodPost, "/api/v1/environments/main/releases/"+rid+"/cancel", nil, nil)
	}

	// =========================================================================
	// Part 2: Rollback picked scope must NEVER expand to trailing unpicked nodes
	// =========================================================================

	// Establish v1 -> v2 across all 4 nodes so all 4 have previous_release_id = v1.
	_ = createRelease("rb-base-v1", "r11-rb-app", artV1, cfgV1.VersionID, allNodeIDs)
	completeRelease([]int{0, 1, 2, 3}, []string{"succeeded", "succeeded", "succeeded", "succeeded"})
	relV2 := createRelease("rb-upg-v2", "r11-rb-app", artV2, cfgV2.VersionID, allNodeIDs)
	completeRelease([]int{0, 1, 2, 3}, []string{"succeeded", "succeeded", "succeeded", "succeeded"})

	// 2a. Non-contiguous rollback [node-1, node-3]: MUST roll back ONLY node-1 & node-3 (NOT node-2 or node-4).
	rbNCResp, rbNCRaw := doJSON(http.MethodPost, "/api/v1/environments/main/releases/"+relV2.ID+"/rollback",
		map[string]any{"nodeIds": []string{nodes[0].ID, nodes[2].ID}},
		map[string]string{"Idempotency-Key": "idem-rb-noncontig"})
	if rbNCResp.StatusCode != http.StatusCreated {
		t.Fatalf("non-contiguous rollback status=%d want 201: %s", rbNCResp.StatusCode, string(rbNCRaw))
	}
	var rbNC release.ReleaseRecord
	_ = json.Unmarshal(rbNCRaw, &rbNC)
	if got := taskNodeIDs(rbNC); !slices.Equal(got, []string{nodes[0].ID, nodes[2].ID}) {
		t.Fatalf("non-contiguous rollback targeted %v, want [%s %s]", got, nodes[0].ID, nodes[2].ID)
	}
	if rbNC.ArtifactID != artV1 || rbNC.ConfigVersionID != cfgV1.VersionID {
		t.Fatalf("rollback did not restore v1 artifact/config: %+v", rbNC)
	}
	// Replay same subset with same Idempotency-Key -> 200; conflicting subset -> 409 zero writes.
	beforeRbIdem := snapshotCounts(t)
	rbRepResp, rbRepRaw := doJSON(http.MethodPost, "/api/v1/environments/main/releases/"+relV2.ID+"/rollback",
		map[string]any{"nodeIds": []string{nodes[2].ID, nodes[0].ID}},
		map[string]string{"Idempotency-Key": "idem-rb-noncontig"})
	if rbRepResp.StatusCode != http.StatusOK {
		t.Fatalf("rollback idempotent replay status=%d want 200: %s", rbRepResp.StatusCode, string(rbRepRaw))
	}
	rbConfResp, _ := doJSON(http.MethodPost, "/api/v1/environments/main/releases/"+relV2.ID+"/rollback",
		map[string]any{"nodeIds": []string{nodes[1].ID}},
		map[string]string{"Idempotency-Key": "idem-rb-noncontig"})
	if rbConfResp.StatusCode != http.StatusConflict {
		t.Fatalf("rollback conflicting idempotency status=%d want 409", rbConfResp.StatusCode)
	}
	if after := snapshotCounts(t); after != beforeRbIdem {
		t.Fatalf("rollback replay/conflict mutated DB: before=%+v after=%+v", beforeRbIdem, after)
	}

	// 2b. Middle node ONLY rollback [node-2]: MUST roll back ONLY node-2 (NOT node-4).
	rbMidResp, rbMidRaw := doJSON(http.MethodPost, "/api/v1/environments/main/releases/"+relV2.ID+"/rollback",
		map[string]any{"nodeIds": []string{nodes[1].ID}},
		map[string]string{"Idempotency-Key": "idem-rb-mid"})
	if rbMidResp.StatusCode != http.StatusCreated {
		t.Fatalf("middle node rollback status=%d want 201: %s", rbMidResp.StatusCode, string(rbMidRaw))
	}
	var rbMid release.ReleaseRecord
	_ = json.Unmarshal(rbMidRaw, &rbMid)
	if got := taskNodeIDs(rbMid); !slices.Equal(got, []string{nodes[1].ID}) {
		t.Fatalf("middle node rollback targeted %v, want [%s]", got, nodes[1].ID)
	}

	// 2c. Legacy omitted-body rollback (whitespace body "   ") rolls back remaining eligible node-4 only.
	rbRemResp, rbRemRaw := doRaw(http.MethodPost, "/api/v1/environments/main/releases/"+relV2.ID+"/rollback", []byte("   "),
		map[string]string{"Idempotency-Key": "idem-rb-rem"})
	if rbRemResp.StatusCode != http.StatusCreated {
		t.Fatalf("legacy whitespace-body rollback status=%d want 201: %s", rbRemResp.StatusCode, string(rbRemRaw))
	}
	var rbRem release.ReleaseRecord
	_ = json.Unmarshal(rbRemRaw, &rbRem)
	if got := taskNodeIDs(rbRem); !slices.Equal(got, []string{nodes[3].ID}) {
		t.Fatalf("legacy remaining rollback targeted %v, want [%s]", got, nodes[3].ID)
	}
	for _, rid := range []string{rbNC.ID, rbMid.ID, rbRem.ID} {
		doJSON(http.MethodPost, "/api/v1/environments/main/releases/"+rid+"/cancel", nil, nil)
	}

	// 2d. First node ONLY rollback on a fresh 3-node release, plus ONLY ineligible first node on rollback (409, zero writes).
	_ = createRelease("rb2-v1", "r11-rb-first", artV1, cfgV1.VersionID, allNodeIDs[:3])
	completeRelease([]int{0, 1, 2}, []string{"succeeded", "succeeded", "succeeded"})
	relRbFirst := createRelease("rb2-v2", "r11-rb-first", artV2, cfgV2.VersionID, allNodeIDs[:3])
	completeRelease([]int{0, 1, 2}, []string{"succeeded", "succeeded", "succeeded"})

	rbFirstResp, rbFirstRaw := doJSON(http.MethodPost, "/api/v1/environments/main/releases/"+relRbFirst.ID+"/rollback",
		map[string]any{"nodeIds": []string{nodes[0].ID}},
		map[string]string{"Idempotency-Key": "idem-rb-first"})
	if rbFirstResp.StatusCode != http.StatusCreated {
		t.Fatalf("first node rollback status=%d want 201: %s", rbFirstResp.StatusCode, string(rbFirstRaw))
	}
	var rbFirst release.ReleaseRecord
	_ = json.Unmarshal(rbFirstRaw, &rbFirst)
	if got := taskNodeIDs(rbFirst); !slices.Equal(got, []string{nodes[0].ID}) {
		t.Fatalf("first node rollback expanded scope: got %v, want [%s]", got, nodes[0].ID)
	}
	doJSON(http.MethodPost, "/api/v1/environments/main/releases/"+rbFirst.ID+"/cancel", nil, nil)

	// Ineligible first node (failed in v2) while node-2 succeeded in v2: picking ONLY node-1 must 409 with zero writes.
	_ = createRelease("rb3-v1", "r11-rb-inelig", artV1, cfgV1.VersionID, allNodeIDs[:2])
	completeRelease([]int{0, 1}, []string{"succeeded", "succeeded"})
	relRbInelig := createRelease("rb3-v2", "r11-rb-inelig", artV2, cfgV2.VersionID, allNodeIDs[:2])
	completeRelease([]int{0, 1}, []string{"failed", "succeeded"})

	beforeRbInelig := snapshotCounts(t)
	rbIneligResp, rbIneligRaw := doJSON(http.MethodPost, "/api/v1/environments/main/releases/"+relRbInelig.ID+"/rollback",
		map[string]any{"nodeIds": []string{nodes[0].ID}},
		map[string]string{"Idempotency-Key": "idem-rb-inelig-only"})
	if rbIneligResp.StatusCode != http.StatusConflict {
		t.Fatalf("only ineligible first node rollback status=%d want 409: %s", rbIneligResp.StatusCode, string(rbIneligRaw))
	}
	if !strings.Contains(string(rbIneligRaw), nodes[0].Name+"（该节点没有安装成功）") {
		t.Fatalf("ineligible rollback 409 should name skipped node %s, got: %s", nodes[0].Name, string(rbIneligRaw))
	}
	// Missing foreign node on rollback -> 422 with zero writes.
	rbForeignResp, rbForeignRaw := doJSON(http.MethodPost, "/api/v1/environments/main/releases/"+relRbInelig.ID+"/rollback",
		map[string]any{"nodeIds": []string{nodes[1].ID, "not-in-release"}},
		map[string]string{"Idempotency-Key": "idem-rb-foreign"})
	if rbForeignResp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("foreign node rollback status=%d want 422: %s", rbForeignResp.StatusCode, string(rbForeignRaw))
	}
	if !strings.Contains(string(rbForeignRaw), "有 1 个所选节点不在这次发布里") {
		t.Fatalf("foreign node rollback 422 message unexpected: %s", string(rbForeignRaw))
	}
	if after := snapshotCounts(t); after != beforeRbInelig {
		t.Fatalf("rejected rollback wrote DB rows: before=%+v after=%+v", beforeRbInelig, after)
	}
}
