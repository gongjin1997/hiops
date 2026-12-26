package release_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"hiops/internal/app"
	"hiops/internal/httpx"
	iamtoken "hiops/internal/iam/token"
	"hiops/internal/release"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

type eventsAuthHarness struct {
	t         *testing.T
	db        *sql.DB
	srv       *app.Server
	ts        *httptest.Server
	adminPass string
	adminCli  *http.Client
	envB      string
	relA1     string
	relA2     string
	relB1     string
}

type eventsFeedResp struct {
	Items []struct {
		Seq     string `json:"seq"`
		Kind    string `json:"kind"`
		Status  string `json:"status"`
		Message string `json:"message"`
	} `json:"items"`
	Next    string `json:"next"`
	Latest  string `json:"latest"`
	HasMore bool   `json:"hasMore"`
}

type sseFrame struct {
	ID    string
	Event string
	Data  string
}

func newEventsAuthHarness(t *testing.T) *eventsAuthHarness {
	t.Helper()
	dsn := os.Getenv(testkit.DatabaseEnv)
	if dsn == "" {
		t.Skip("requires isolated Postgres (" + testkit.DatabaseEnv + ")")
	}
	db := testkit.FreshDB(t, dsn)
	adminPass := "EvtAuth-" + rand.Text() + "-Aa2!"
	srv, err := app.New(t.Context(), db, app.Options{EnvironmentDSN: dsn, AdminPassword: adminPass})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler(nil))
	t.Cleanup(ts.Close)

	h := &eventsAuthHarness{
		t:         t,
		db:        db,
		srv:       srv,
		ts:        ts,
		adminPass: adminPass,
	}
	h.adminCli = h.loginClient("admin", adminPass)

	// Create peer environment envB.
	resp, raw := h.doClient(h.adminCli, http.MethodPost, "/api/v1/system/environments", map[string]any{
		"name":          "事件鉴权隔离环境B",
		"class":         "staging",
		"defaultTarget": "staging",
	}, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create envB failed: %d %s", resp.StatusCode, string(raw))
	}
	var envResp struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &envResp); err != nil || envResp.ID == "" {
		t.Fatalf("decode envB: %v %s", err, string(raw))
	}
	h.envB = envResp.ID

	h.relA1 = h.seedRelease("main", "evt-auth-a", "evt-auth-rel-a1", true)
	h.relA2 = h.seedRelease("main", "evt-auth-a", "evt-auth-rel-a2", false)
	h.relB1 = h.seedRelease(h.envB, "evt-auth-b", "evt-auth-rel-b1", true)
	return h
}

func (h *eventsAuthHarness) loginClient(username, password string) *http.Client {
	h.t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		h.t.Fatal(err)
	}
	cli := &http.Client{Jar: jar, Timeout: 15 * time.Second}
	resp, raw := h.doClient(cli, http.MethodPost, "/api/v1/login", map[string]string{
		"username": username,
		"password": password,
	}, nil)
	if resp.StatusCode != http.StatusOK {
		h.t.Fatalf("login %s failed: %d %s", username, resp.StatusCode, string(raw))
	}
	return cli
}

func (h *eventsAuthHarness) sessionCookie(cli *http.Client) *http.Cookie {
	h.t.Helper()
	req, err := http.NewRequest(http.MethodGet, h.ts.URL+"/", nil)
	if err != nil {
		h.t.Fatal(err)
	}
	for _, c := range cli.Jar.Cookies(req.URL) {
		if c.Name == httpx.SessionCookieName {
			return c
		}
	}
	h.t.Fatal("missing session cookie in client jar")
	return nil
}

func (h *eventsAuthHarness) doClient(cli *http.Client, method, path string, body any, headers map[string]string) (*http.Response, []byte) {
	h.t.Helper()
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			h.t.Fatal(err)
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, h.ts.URL+path, rdr)
	if err != nil {
		h.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if cli.Jar != nil {
		testkit.AttachCSRF(cli, req)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := cli.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	raw, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		h.t.Fatal(err)
	}
	return resp, raw
}

func (h *eventsAuthHarness) doRawRequest(method, path string, cookie *http.Cookie, headers map[string]string) (*http.Response, []byte) {
	h.t.Helper()
	req, err := http.NewRequest(method, h.ts.URL+path, nil)
	if err != nil {
		h.t.Fatal(err)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := h.ts.Client().Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	raw, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		h.t.Fatal(err)
	}
	return resp, raw
}

func (h *eventsAuthHarness) createUserAndLogin(username, displayName, envID, level string) (userID string, cli *http.Client, cookie *http.Cookie) {
	h.t.Helper()
	resp, raw := h.doClient(h.adminCli, http.MethodPost, "/api/v1/accounts", map[string]any{
		"username": username,
		"name":     displayName,
	}, nil)
	if resp.StatusCode != http.StatusCreated {
		h.t.Fatalf("create account %s failed: %d %s", username, resp.StatusCode, string(raw))
	}
	var created struct {
		Account struct {
			ID string `json:"id"`
		} `json:"account"`
		TemporaryPassword string `json:"temporaryPassword"`
	}
	if err := json.Unmarshal(raw, &created); err != nil || created.Account.ID == "" {
		h.t.Fatalf("decode account %s: %v %s", username, err, string(raw))
	}
	if envID != "" && level != "" {
		mResp, mRaw := h.doClient(h.adminCli, http.MethodPut, "/api/v1/system/environments/"+envID+"/members/"+created.Account.ID, map[string]any{
			"level": level,
		}, nil)
		if mResp.StatusCode != http.StatusOK && mResp.StatusCode != http.StatusCreated {
			h.t.Fatalf("assign %s to %s(%s) failed: %d %s", username, envID, level, mResp.StatusCode, string(mRaw))
		}
	}
	pass := "User-" + rand.Text() + "-Aa2!"
	tmpCli := h.loginClient(username, created.TemporaryPassword)
	pResp, pRaw := h.doClient(tmpCli, http.MethodPost, "/api/v1/me/password", map[string]string{
		"current": created.TemporaryPassword,
		"new":     pass,
	}, nil)
	if pResp.StatusCode != http.StatusOK {
		h.t.Fatalf("activate password %s failed: %d %s", username, pResp.StatusCode, string(pRaw))
	}
	cli = h.loginClient(username, pass)
	return created.Account.ID, cli, h.sessionCookie(cli)
}

func (h *eventsAuthHarness) createPAT(cli *http.Client, name string) (rawToken, tokenID string) {
	h.t.Helper()
	resp, raw := h.doClient(cli, http.MethodPost, "/api/v1/me/tokens", map[string]any{
		"name":          name,
		"expiresInDays": 30,
	}, nil)
	if resp.StatusCode != http.StatusCreated {
		h.t.Fatalf("create PAT %s failed: %d %s", name, resp.StatusCode, string(raw))
	}
	var out iamtoken.TokenCreateResponse
	if err := json.Unmarshal(raw, &out); err != nil || out.Token == "" || out.Item.ID == "" {
		h.t.Fatalf("decode PAT %s: %v %s", name, err, string(raw))
	}
	return out.Token, out.Item.ID
}

func (h *eventsAuthHarness) seedRelease(envID, appName, idemKey string, addProgress bool) string {
	h.t.Helper()
	nodeResp, nodeRaw := h.doClient(h.adminCli, http.MethodPost, "/api/v1/environments/"+envID+"/nodes", map[string]any{
		"name":        "node-" + idemKey,
		"environment": "staging",
		"address":     "192.0.2.77",
	}, nil)
	if nodeResp.StatusCode != http.StatusCreated {
		h.t.Fatalf("register node %s failed: %d %s", idemKey, nodeResp.StatusCode, string(nodeRaw))
	}
	var node struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal(nodeRaw, &node); err != nil {
		h.t.Fatal(err)
	}

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("name", appName+"-"+idemKey)
	_ = mw.WriteField("version", "1.0.0")
	fw, err := mw.CreateFormFile("file", idemKey+".tar.gz")
	if err != nil {
		h.t.Fatal(err)
	}
	_, _ = fw.Write([]byte("payload-" + idemKey))
	_ = mw.Close()
	artReq, err := http.NewRequest(http.MethodPost, h.ts.URL+"/api/v1/environments/"+envID+"/artifacts", &buf)
	if err != nil {
		h.t.Fatal(err)
	}
	artReq.Header.Set("Content-Type", mw.FormDataContentType())
	testkit.AttachCSRF(h.adminCli, artReq)
	artResp, err := h.adminCli.Do(artReq)
	if err != nil {
		h.t.Fatal(err)
	}
	artRaw, _ := io.ReadAll(artResp.Body)
	_ = artResp.Body.Close()
	if artResp.StatusCode != http.StatusCreated {
		h.t.Fatalf("upload artifact %s failed: %d %s", idemKey, artResp.StatusCode, string(artRaw))
	}
	var art struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(artRaw, &art)

	cfgResp, cfgRaw := h.doClient(h.adminCli, http.MethodPost, "/api/v1/environments/"+envID+"/configs", map[string]any{
		"name":        "cfg-" + idemKey,
		"environment": "staging",
		"content":     "KEY=" + idemKey + "\n",
	}, nil)
	if cfgResp.StatusCode != http.StatusCreated {
		h.t.Fatalf("create config %s failed: %d %s", idemKey, cfgResp.StatusCode, string(cfgRaw))
	}
	var cfg struct {
		VersionID string `json:"versionId"`
	}
	_ = json.Unmarshal(cfgRaw, &cfg)

	relResp, relRaw := h.doClient(h.adminCli, http.MethodPost, "/api/v1/environments/"+envID+"/releases", map[string]any{
		"name":            "发布-" + idemKey,
		"application":     appName,
		"environment":     "staging",
		"artifactId":      art.ID,
		"configVersionId": cfg.VersionID,
		"nodeIds":         []string{node.ID},
	}, map[string]string{"Idempotency-Key": idemKey})
	if relResp.StatusCode != http.StatusCreated {
		h.t.Fatalf("create release %s failed: %d %s", idemKey, relResp.StatusCode, string(relRaw))
	}
	var rel release.ReleaseRecord
	if err := json.Unmarshal(relRaw, &rel); err != nil {
		h.t.Fatal(err)
	}
	if addProgress {
		claimReq, _ := http.NewRequest(http.MethodPost, h.ts.URL+"/agent/v1/claim", nil)
		claimReq.Header.Set("Authorization", "Bearer "+node.Token)
		claimReq.Header.Set("X-Node-ID", node.ID)
		claimResp, err := h.ts.Client().Do(claimReq)
		if err != nil {
			h.t.Fatal(err)
		}
		var claimed struct {
			Work *release.ReleaseWork `json:"work"`
		}
		_ = json.NewDecoder(claimResp.Body).Decode(&claimed)
		_ = claimResp.Body.Close()
		if claimed.Work == nil {
			h.t.Fatalf("expected claimed work for %s", idemKey)
		}
		for _, step := range []struct {
			status   string
			progress int
			msg      string
		}{
			{"running", 25, "downloading"},
			{"running", 75, "installing"},
			{"succeeded", 100, "done"},
		} {
			body, _ := json.Marshal(map[string]any{
				"leaseToken": claimed.Work.LeaseToken,
				"status":     step.status,
				"progress":   step.progress,
				"message":    step.msg,
			})
			repReq, _ := http.NewRequest(http.MethodPost, h.ts.URL+"/agent/v1/tasks/"+claimed.Work.TaskID+"/report", bytes.NewReader(body))
			repReq.Header.Set("Content-Type", "application/json")
			repReq.Header.Set("Authorization", "Bearer "+node.Token)
			repReq.Header.Set("X-Node-ID", node.ID)
			repResp, err := h.ts.Client().Do(repReq)
			if err != nil {
				h.t.Fatal(err)
			}
			_ = repResp.Body.Close()
			if repResp.StatusCode != http.StatusOK {
				h.t.Fatalf("agent report %s failed: %d", step.msg, repResp.StatusCode)
			}
		}
	}
	return rel.ID
}

func (h *eventsAuthHarness) insertEvent(releaseID, msg string) int64 {
	h.t.Helper()
	var seq int64
	err := h.db.QueryRowContext(h.t.Context(),
		`INSERT INTO release_events(release_id,kind,status,progress,message) VALUES($1,'task.progress','running',50,$2) RETURNING seq`,
		releaseID, msg).Scan(&seq)
	if err != nil {
		h.t.Fatalf("insert synthetic release event: %v", err)
	}
	return seq
}

func (h *eventsAuthHarness) allEventSeqs(releaseID string) []int64 {
	h.t.Helper()
	rows, err := h.db.QueryContext(h.t.Context(), `SELECT seq FROM release_events WHERE release_id=$1 ORDER BY seq`, releaseID)
	if err != nil {
		h.t.Fatal(err)
	}
	defer rows.Close()
	var seqs []int64
	for rows.Next() {
		var seq int64
		if err := rows.Scan(&seq); err != nil {
			h.t.Fatal(err)
		}
		seqs = append(seqs, seq)
	}
	if err := rows.Err(); err != nil {
		h.t.Fatal(err)
	}
	return seqs
}

func openSSEStream(t *testing.T, ctx context.Context, client *http.Client, url string, cookie *http.Cookie, headers map[string]string) (*http.Response, *bufio.Scanner) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp, bufio.NewScanner(resp.Body)
}

func readNextSSEFrame(scanner *bufio.Scanner) (sseFrame, bool) {
	var f sseFrame
	hasFields := false
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if hasFields {
				return f, true
			}
			continue
		}
		if strings.HasPrefix(line, "id:") {
			f.ID = strings.TrimSpace(strings.TrimPrefix(line, "id:"))
			hasFields = true
		} else if strings.HasPrefix(line, "event:") {
			f.Event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			hasFields = true
		} else if strings.HasPrefix(line, "data:") {
			part := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if f.Data != "" {
				f.Data += "\n"
			}
			f.Data += part
			hasFields = true
		}
	}
	if hasFields {
		return f, true
	}
	return sseFrame{}, false
}

func TestReleaseEventsAuthMatrixJSONAndSSEPostgres(t *testing.T) {
	h := newEventsAuthHarness(t)

	adminCookie := h.sessionCookie(h.adminCli)
	adminPAT, _ := h.createPAT(h.adminCli, "admin-events-pat")

	_, readerACli, readerACookie := h.createUserAndLogin("evt-reader-a", "事件只读成员A", "main", "read")
	readerAPAT, readerAPATID := h.createPAT(readerACli, "reader-a-events-pat")

	_, operatorACli, _ := h.createUserAndLogin("evt-op-a", "事件操作成员A", "main", "operate")
	operatorAPAT, _ := h.createPAT(operatorACli, "op-a-events-pat")

	_, readerBCli, readerBCookie := h.createUserAndLogin("evt-reader-b", "事件只读成员B", h.envB, "read")
	readerBPAT, _ := h.createPAT(readerBCli, "reader-b-events-pat")

	// Also prepare an explicitly revoked PAT and an expired PAT for mixed-credential tests.
	revokedPAT, revokedPATID := h.createPAT(readerACli, "revoked-mixed-pat")
	delResp, delRaw := h.doClient(readerACli, http.MethodDelete, "/api/v1/me/tokens/"+revokedPATID, nil, nil)
	if delResp.StatusCode != http.StatusOK {
		t.Fatalf("revoke PAT failed: %d %s", delResp.StatusCode, string(delRaw))
	}
	expiredPAT, expiredPATID := h.createPAT(readerACli, "expired-mixed-pat")
	if _, err := h.db.Exec(`UPDATE iam_tokens SET expires_at=clock_timestamp()-interval '5 minutes' WHERE id=$1`, expiredPATID); err != nil {
		t.Fatal(err)
	}

	evPathA := "/api/v1/environments/main/releases/" + h.relA1 + "/events"
	evPathB := "/api/v1/environments/" + h.envB + "/releases/" + h.relB1 + "/events"
	wantSeqsA := h.allEventSeqs(h.relA1)
	if len(wantSeqsA) < 4 {
		t.Fatalf("expected >=4 events on relA1, got %d", len(wantSeqsA))
	}

	// 1. Allowed: PAT (admin, read member, operate member) and Cookie can read /releases AND /releases/{id}/events (JSON + SSE).
	for _, tc := range []struct {
		name   string
		cookie *http.Cookie
		bearer string
	}{
		{"admin-pat", nil, adminPAT},
		{"reader-a-pat", nil, readerAPAT},
		{"operator-a-pat", nil, operatorAPAT},
		{"reader-a-cookie", readerACookie, ""},
		{"valid-pat-with-stale-cookie", &http.Cookie{Name: httpx.SessionCookieName, Value: "stale-" + store.UID()}, readerAPAT},
	} {
		t.Run("allowed/"+tc.name, func(t *testing.T) {
			hdr := map[string]string{}
			if tc.bearer != "" {
				hdr["Authorization"] = "Bearer " + tc.bearer
			}
			listResp, listRaw := h.doRawRequest(http.MethodGet, "/api/v1/environments/main/releases", tc.cookie, hdr)
			if listResp.StatusCode != http.StatusOK {
				t.Fatalf("GET /releases status=%d want 200: %s", listResp.StatusCode, string(listRaw))
			}
			evResp, evRaw := h.doRawRequest(http.MethodGet, evPathA+"?after=0", tc.cookie, hdr)
			if evResp.StatusCode != http.StatusOK {
				t.Fatalf("GET /events JSON status=%d want 200: %s", evResp.StatusCode, string(evRaw))
			}
			var feed eventsFeedResp
			if err := json.Unmarshal(evRaw, &feed); err != nil {
				t.Fatalf("decode events JSON: %v %s", err, string(evRaw))
			}
			if len(feed.Items) != len(wantSeqsA) {
				t.Fatalf("JSON events count=%d want %d", len(feed.Items), len(wantSeqsA))
			}

			sseCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			sseResp, scanner := openSSEStream(t, sseCtx, h.ts.Client(), h.ts.URL+evPathA+"?stream=1&after=0", tc.cookie, hdr)
			defer sseResp.Body.Close()
			if sseResp.StatusCode != http.StatusOK || !strings.HasPrefix(sseResp.Header.Get("Content-Type"), "text/event-stream") {
				body, _ := io.ReadAll(sseResp.Body)
				t.Fatalf("GET /events SSE status=%d ct=%q body=%s", sseResp.StatusCode, sseResp.Header.Get("Content-Type"), string(body))
			}
			var gotIDs []int64
			for len(gotIDs) < len(wantSeqsA) {
				frame, ok := readNextSSEFrame(scanner)
				if !ok {
					t.Fatalf("SSE ended early after %d/%d events", len(gotIDs), len(wantSeqsA))
				}
				if frame.Event != "progress" {
					t.Fatalf("unexpected SSE event %q frame=%+v", frame.Event, frame)
				}
				idVal, err := strconv.ParseInt(frame.ID, 10, 64)
				if err != nil {
					t.Fatalf("bad SSE id %q: %v", frame.ID, err)
				}
				gotIDs = append(gotIDs, idVal)
			}
			cancel()
			if !slices.Equal(gotIDs, wantSeqsA) {
				t.Fatalf("SSE seqs=%v want=%v", gotIDs, wantSeqsA)
			}
		})
	}

	// 2. Denied cases: missing, forged, disabled service account, expired, revoked, cross-env, mixed credentials (no downgrade!).
	deniedCases := []struct {
		name     string
		path     string
		cookie   *http.Cookie
		headers  map[string]string
		wantCode int
	}{
		{"missing-auth", evPathA, nil, nil, http.StatusUnauthorized},
		{"forged-pat", evPathA, nil, map[string]string{"Authorization": "Bearer " + iamtoken.PATTokenPrefix + "forged0123456789abcdef0123456789"}, http.StatusUnauthorized},
		{"forged-service-account-token", evPathA, nil, map[string]string{"Authorization": "Bearer " + iamtoken.ServiceAccountTokenPrefix + "retired0123456789abcdef"}, http.StatusUnauthorized},
		{"forged-unknown-bearer", evPathA, nil, map[string]string{"Authorization": "Bearer unknown-forged-token"}, http.StatusUnauthorized},
		{"forged-basic-auth", evPathA, nil, map[string]string{"Authorization": "Basic dXNlcjpwYXNz"}, http.StatusUnauthorized},
		{"forged-cookie", evPathA, &http.Cookie{Name: httpx.SessionCookieName, Value: "forged-" + store.UID()}, nil, http.StatusUnauthorized},
		{"revoked-pat", evPathA, nil, map[string]string{"Authorization": "Bearer " + revokedPAT}, http.StatusUnauthorized},
		{"expired-pat", evPathA, nil, map[string]string{"Authorization": "Bearer " + expiredPAT}, http.StatusUnauthorized},
		// Cross-environment isolation (anti-enumeration 404).
		{"cross-env-readerA-pat-to-envB", evPathB, nil, map[string]string{"Authorization": "Bearer " + readerAPAT}, http.StatusNotFound},
		{"cross-env-readerA-cookie-to-envB", evPathB, readerACookie, nil, http.StatusNotFound},
		{"cross-env-readerB-pat-to-main", evPathA, nil, map[string]string{"Authorization": "Bearer " + readerBPAT}, http.StatusNotFound},
		{"cross-env-readerB-cookie-to-main", evPathA, readerBCookie, nil, http.StatusNotFound},
		{"cross-env-release-mismatch-pat", "/api/v1/environments/" + h.envB + "/releases/" + h.relA1 + "/events", nil, map[string]string{"Authorization": "Bearer " + readerBPAT}, http.StatusNotFound},
		{"cross-env-release-mismatch-admin-pat", "/api/v1/environments/" + h.envB + "/releases/" + h.relA1 + "/events", nil, map[string]string{"Authorization": "Bearer " + adminPAT}, http.StatusNotFound},
		// Mixed credentials MUST NOT downgrade to adminCookie!
		{"mixed-readerA-pat-plus-admin-cookie-on-envB", evPathB, adminCookie, map[string]string{"Authorization": "Bearer " + readerAPAT}, http.StatusNotFound},
		{"mixed-revoked-pat-plus-admin-cookie", evPathA, adminCookie, map[string]string{"Authorization": "Bearer " + revokedPAT}, http.StatusUnauthorized},
		{"mixed-expired-pat-plus-admin-cookie", evPathA, adminCookie, map[string]string{"Authorization": "Bearer " + expiredPAT}, http.StatusUnauthorized},
		{"mixed-forged-pat-plus-admin-cookie", evPathA, adminCookie, map[string]string{"Authorization": "Bearer " + iamtoken.PATTokenPrefix + "forged99999999999999999999999999"}, http.StatusUnauthorized},
		{"mixed-sa-token-plus-admin-cookie", evPathA, adminCookie, map[string]string{"Authorization": "Bearer " + iamtoken.ServiceAccountTokenPrefix + "retired999999999999"}, http.StatusUnauthorized},
		{"mixed-unknown-bearer-plus-admin-cookie", evPathA, adminCookie, map[string]string{"Authorization": "Bearer random-forged-bearer"}, http.StatusUnauthorized},
		{"mixed-lowercase-bearer-plus-admin-cookie", evPathA, adminCookie, map[string]string{"Authorization": "bearer " + revokedPAT}, http.StatusUnauthorized},
		{"mixed-basic-plus-admin-cookie", evPathA, adminCookie, map[string]string{"Authorization": "Basic dXNlcjpwYXNz"}, http.StatusUnauthorized},
	}
	for _, tc := range deniedCases {
		t.Run("denied/"+tc.name, func(t *testing.T) {
			for _, mode := range []struct {
				label  string
				suffix string
			}{
				{"json", "?after=0"},
				{"sse", "?stream=1&after=0"},
			} {
				resp, raw := h.doRawRequest(http.MethodGet, tc.path+mode.suffix, tc.cookie, tc.headers)
				if resp.StatusCode != tc.wantCode {
					t.Fatalf("%s %s status=%d want %d: %s", tc.name, mode.label, resp.StatusCode, tc.wantCode, string(raw))
				}
				if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
					t.Fatalf("%s %s unexpectedly opened SSE stream", tc.name, mode.label)
				}
			}
		})
	}

	// 3. Duplicate Authorization headers must be rejected with 401 (no ambiguity/smuggling).
	t.Run("denied/duplicate-authorization-headers", func(t *testing.T) {
		for _, suffix := range []string{"?after=0", "?stream=1&after=0"} {
			req, err := http.NewRequest(http.MethodGet, h.ts.URL+evPathA+suffix, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Add("Authorization", "Bearer "+readerAPAT)
			req.Header.Add("Authorization", "Bearer "+iamtoken.PATTokenPrefix+"other0000000000000000")
			req.AddCookie(adminCookie)
			resp, err := h.ts.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("duplicate auth header %s status=%d want 401: %s", suffix, resp.StatusCode, string(raw))
			}
		}
	})

	// 4. Foreign cursor rejection (409) for PAT.
	t.Run("cursor/foreign-release-seq-pat", func(t *testing.T) {
		seqsA2 := h.allEventSeqs(h.relA2)
		if len(seqsA2) == 0 {
			t.Fatal("expected relA2 to have initial event")
		}
		// relA1 seq[0] < relA2 latest and does not belong to relA2 -> 409.
		for _, suffix := range []string{"?after=" + strconv.FormatInt(wantSeqsA[0], 10), "?stream=1&after=" + strconv.FormatInt(wantSeqsA[0], 10)} {
			resp, raw := h.doRawRequest(http.MethodGet, "/api/v1/environments/main/releases/"+h.relA2+"/events"+suffix, nil, map[string]string{
				"Authorization": "Bearer " + readerAPAT,
			})
			if resp.StatusCode != http.StatusConflict {
				t.Fatalf("foreign cursor PAT %s status=%d want 409: %s", suffix, resp.StatusCode, string(raw))
			}
		}
	})

	// 5. Same-user credential separation: logging out Cookie keeps PAT working; revoking PAT does not downgrade to another valid Cookie.
	t.Run("mixed/same-user-credential-isolation", func(t *testing.T) {
		logoutResp, logoutRaw := h.doClient(readerACli, http.MethodPost, "/api/v1/logout", nil, nil)
		if logoutResp.StatusCode != http.StatusOK {
			t.Fatalf("readerA logout failed: %d %s", logoutResp.StatusCode, string(logoutRaw))
		}
		// Old Cookie now fails (401), but PAT still succeeds (200).
		cResp, _ := h.doRawRequest(http.MethodGet, evPathA+"?after=0", readerACookie, nil)
		if cResp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("logged-out cookie status=%d want 401", cResp.StatusCode)
		}
		pResp, pRaw := h.doRawRequest(http.MethodGet, evPathA+"?after=0", nil, map[string]string{"Authorization": "Bearer " + readerAPAT})
		if pResp.StatusCode != http.StatusOK {
			t.Fatalf("PAT after cookie logout status=%d want 200: %s", pResp.StatusCode, string(pRaw))
		}
		// Revoke readerAPAT via admin endpoint; request with revoked readerAPAT + valid adminCookie MUST get 401.
		revResp, revRaw := h.doClient(h.adminCli, http.MethodDelete, "/api/v1/system/tokens/"+readerAPATID, nil, nil)
		if revResp.StatusCode != http.StatusOK {
			t.Fatalf("admin revoke readerAPAT failed: %d %s", revResp.StatusCode, string(revRaw))
		}
		mResp, mRaw := h.doRawRequest(http.MethodGet, evPathA+"?after=0", adminCookie, map[string]string{"Authorization": "Bearer " + readerAPAT})
		if mResp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("revoked PAT + valid adminCookie status=%d want 401: %s", mResp.StatusCode, string(mRaw))
		}
	})

	// 6. Direct handler invocation via Service.Project (without AuthorizeMiddleware) also recognizes PAT SubjectType.
	t.Run("direct-project-auth-pat", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc("GET /api/v1/environments/{project}/releases/{release}/events", h.srv.ReleaseService().ReleaseEvents)

		req := httptest.NewRequest(http.MethodGet, evPathA+"?after=0", nil)
		req.Header.Set("Authorization", "Bearer "+operatorAPAT)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("direct ReleaseEvents with PAT status=%d want 200: %s", rec.Code, rec.Body.String())
		}

		// Forged unknown bearer + valid adminCookie must still be rejected with 401 even without AuthorizeMiddleware!
		badReq := httptest.NewRequest(http.MethodGet, evPathA+"?after=0", nil)
		badReq.Header.Set("Authorization", "Bearer random-unknown")
		badReq.AddCookie(adminCookie)
		badRec := httptest.NewRecorder()
		mux.ServeHTTP(badRec, badReq)
		if badRec.Code != http.StatusUnauthorized {
			t.Fatalf("direct ReleaseEvents with unknown bearer + cookie status=%d want 401: %s", badRec.Code, badRec.Body.String())
		}
	})
}

func TestReleaseEventsPATInvalidationMidStreamPostgres(t *testing.T) {
	h := newEventsAuthHarness(t)
	adminCookie := h.sessionCookie(h.adminCli)
	evPathA := "/api/v1/environments/main/releases/" + h.relA1 + "/events"

	uidActive, activeCli, _ := h.createUserAndLogin("sse-pat-main", "流中令牌主体", "main", "read")
	uidDisable, disableCli, _ := h.createUserAndLogin("sse-pat-dis", "流中停账号令牌", "main", "read")

	regrantMember := func(t *testing.T, uid string) {
		t.Helper()
		r, b := h.doClient(h.adminCli, http.MethodPut, "/api/v1/system/environments/main/members/"+uid, map[string]any{"level": "read"}, nil)
		if r.StatusCode != http.StatusOK && r.StatusCode != http.StatusCreated {
			t.Fatalf("regrant member %s failed: %d %s", uid, r.StatusCode, string(b))
		}
	}

	assertSSEStopsWithRevokedNoLeak := func(t *testing.T, cookie *http.Cookie, headers map[string]string, sentinel string, invalidate func(), wantFollowupStatus int) {
		t.Helper()
		initialSeqs := h.allEventSeqs(h.relA1)
		ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
		defer cancel()

		resp, scanner := openSSEStream(t, ctx, h.ts.Client(), h.ts.URL+evPathA+"?stream=1&after=0", cookie, headers)
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(resp.Body)
			t.Fatalf("open SSE status=%d want 200: %s", resp.StatusCode, string(body))
		}
		for i := 0; i < len(initialSeqs); i++ {
			frame, ok := readNextSSEFrame(scanner)
			if !ok || frame.Event != "progress" {
				t.Fatalf("expected initial progress event %d/%d, got ok=%v frame=%+v", i+1, len(initialSeqs), ok, frame)
			}
		}

		// Trigger invalidation and immediately insert a new event that MUST NOT leak to this stream!
		invalidate()
		h.insertEvent(h.relA1, sentinel)

		sawRevoked := false
		for {
			frame, ok := readNextSSEFrame(scanner)
			if !ok {
				break
			}
			if strings.Contains(frame.Data, sentinel) {
				t.Fatalf("SSE leaked post-invalidation event %q: %+v", sentinel, frame)
			}
			if frame.Event == "revoked" {
				sawRevoked = true
				continue
			}
			t.Fatalf("unexpected post-invalidation SSE frame: %+v", frame)
		}
		if ctx.Err() != nil {
			t.Fatalf("SSE did not terminate promptly after invalidation: %v", ctx.Err())
		}
		if !sawRevoked {
			t.Fatal("expected SSE to emit event: revoked before closing")
		}

		// Subsequent JSON & SSE requests must also be rejected cleanly.
		for _, suffix := range []string{"?after=0", "?stream=1&after=0"} {
			fResp, fRaw := h.doRawRequest(http.MethodGet, evPathA+suffix, cookie, headers)
			if fResp.StatusCode != wantFollowupStatus {
				t.Fatalf("followup %s status=%d want %d: %s", suffix, fResp.StatusCode, wantFollowupStatus, string(fRaw))
			}
		}
	}

	t.Run("pat-revoked-mid-stream", func(t *testing.T) {
		pat, patID := h.createPAT(activeCli, "sse-pat-rev")
		assertSSEStopsWithRevokedNoLeak(t, nil, map[string]string{"Authorization": "Bearer " + pat}, "secret-after-pat-revoke", func() {
			r, b := h.doClient(activeCli, http.MethodDelete, "/api/v1/me/tokens/"+patID, nil, nil)
			if r.StatusCode != http.StatusOK {
				t.Fatalf("delete PAT failed: %d %s", r.StatusCode, string(b))
			}
		}, http.StatusUnauthorized)
	})

	t.Run("pat-expired-mid-stream", func(t *testing.T) {
		pat, patID := h.createPAT(activeCli, "sse-pat-exp")
		assertSSEStopsWithRevokedNoLeak(t, nil, map[string]string{"Authorization": "Bearer " + pat}, "secret-after-pat-expire", func() {
			if _, err := h.db.Exec(`UPDATE iam_tokens SET expires_at=clock_timestamp()-interval '1 second' WHERE id=$1`, patID); err != nil {
				t.Fatal(err)
			}
		}, http.StatusUnauthorized)
	})

	t.Run("pat-account-disabled-mid-stream", func(t *testing.T) {
		pat, _ := h.createPAT(disableCli, "sse-pat-dis")
		assertSSEStopsWithRevokedNoLeak(t, nil, map[string]string{"Authorization": "Bearer " + pat}, "secret-after-pat-disable", func() {
			if _, err := h.db.Exec(`UPDATE iam_users SET account_status='disabled' WHERE id=$1`, uidDisable); err != nil {
				t.Fatal(err)
			}
		}, http.StatusUnauthorized)
	})

	t.Run("pat-membership-revoked-mid-stream", func(t *testing.T) {
		pat, _ := h.createPAT(activeCli, "sse-pat-mem")
		assertSSEStopsWithRevokedNoLeak(t, nil, map[string]string{"Authorization": "Bearer " + pat}, "secret-after-pat-unmember", func() {
			r, b := h.doClient(h.adminCli, http.MethodDelete, "/api/v1/system/environments/main/members/"+uidActive, nil, nil)
			if r.StatusCode != http.StatusOK && r.StatusCode != http.StatusNoContent {
				t.Fatalf("remove member failed: %d %s", r.StatusCode, string(b))
			}
		}, http.StatusNotFound)
		regrantMember(t, uidActive)
	})

	t.Run("mixed-pat-revoked-with-live-admin-cookie-no-downgrade", func(t *testing.T) {
		pat, patID := h.createPAT(activeCli, "sse-mix-rev")
		assertSSEStopsWithRevokedNoLeak(t, adminCookie, map[string]string{"Authorization": "Bearer " + pat}, "secret-after-mixed-revoke", func() {
			r, b := h.doClient(activeCli, http.MethodDelete, "/api/v1/me/tokens/"+patID, nil, nil)
			if r.StatusCode != http.StatusOK {
				t.Fatalf("revoke mixed PAT failed: %d %s", r.StatusCode, string(b))
			}
		}, http.StatusUnauthorized)
	})

	t.Run("mixed-pat-unmembered-with-live-admin-cookie-no-downgrade", func(t *testing.T) {
		pat, _ := h.createPAT(activeCli, "sse-mix-mem")
		assertSSEStopsWithRevokedNoLeak(t, adminCookie, map[string]string{"Authorization": "Bearer " + pat}, "secret-after-mixed-unmember", func() {
			r, b := h.doClient(h.adminCli, http.MethodDelete, "/api/v1/system/environments/main/members/"+uidActive, nil, nil)
			if r.StatusCode != http.StatusOK && r.StatusCode != http.StatusNoContent {
				t.Fatalf("remove mixed member failed: %d %s", r.StatusCode, string(b))
			}
		}, http.StatusNotFound)
	})
}

func TestReleaseEventsCookieInvalidationMidStreamPostgres(t *testing.T) {
	h := newEventsAuthHarness(t)
	evPathA := "/api/v1/environments/main/releases/" + h.relA1 + "/events"

	createFreshCookieUser := func(username, displayName string) (string, string, *http.Cookie) {
		resp, raw := h.doClient(h.adminCli, http.MethodPost, "/api/v1/accounts", map[string]any{
			"username": username,
			"name":     displayName,
		}, nil)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("create account %s failed: %d %s", username, resp.StatusCode, string(raw))
		}
		var created struct {
			Account struct {
				ID string `json:"id"`
			} `json:"account"`
			TemporaryPassword string `json:"temporaryPassword"`
		}
		if err := json.Unmarshal(raw, &created); err != nil || created.Account.ID == "" {
			t.Fatalf("decode account %s: %v %s", username, err, string(raw))
		}
		mResp, mRaw := h.doClient(h.adminCli, http.MethodPut, "/api/v1/system/environments/main/members/"+created.Account.ID, map[string]any{"level": "read"}, nil)
		if mResp.StatusCode != http.StatusOK && mResp.StatusCode != http.StatusCreated {
			t.Fatalf("assign %s failed: %d %s", username, mResp.StatusCode, string(mRaw))
		}
		pass := "CkUser-" + rand.Text() + "-Aa2!"
		tmpCli := h.loginClient(username, created.TemporaryPassword)
		pResp, pRaw := h.doClient(tmpCli, http.MethodPost, "/api/v1/me/password", map[string]string{
			"current": created.TemporaryPassword,
			"new":     pass,
		}, nil)
		if pResp.StatusCode != http.StatusOK {
			t.Fatalf("activate password %s failed: %d %s", username, pResp.StatusCode, string(pRaw))
		}
		cli := h.loginClient(username, pass)
		return created.Account.ID, pass, h.sessionCookie(cli)
	}

	uidMain, mainPass, _ := createFreshCookieUser("sse-ck-main", "流中会话主体")
	uidDisable, _, ckDisable := createFreshCookieUser("sse-ck-dis", "流中停账号会话")
	uidPwd, _, ckPwd := createFreshCookieUser("sse-ck-pwd", "流中强制改密")

	assertCookieSSEStopsWithRevokedNoLeak := func(t *testing.T, ck *http.Cookie, sentinel string, invalidate func(), wantFollowupStatus int) {
		t.Helper()
		initialSeqs := h.allEventSeqs(h.relA1)
		ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
		defer cancel()

		resp, scanner := openSSEStream(t, ctx, h.ts.Client(), h.ts.URL+evPathA+"?stream=1&after=0", ck, nil)
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(resp.Body)
			t.Fatalf("open SSE status=%d want 200: %s", resp.StatusCode, string(body))
		}
		for i := 0; i < len(initialSeqs); i++ {
			frame, ok := readNextSSEFrame(scanner)
			if !ok || frame.Event != "progress" {
				t.Fatalf("expected initial progress event %d/%d, got ok=%v frame=%+v", i+1, len(initialSeqs), ok, frame)
			}
		}

		invalidate()
		h.insertEvent(h.relA1, sentinel)

		sawRevoked := false
		for {
			frame, ok := readNextSSEFrame(scanner)
			if !ok {
				break
			}
			if strings.Contains(frame.Data, sentinel) {
				t.Fatalf("SSE leaked post-invalidation event %q: %+v", sentinel, frame)
			}
			if frame.Event == "revoked" {
				sawRevoked = true
				continue
			}
			t.Fatalf("unexpected post-invalidation SSE frame: %+v", frame)
		}
		if ctx.Err() != nil {
			t.Fatalf("SSE did not terminate promptly after invalidation: %v", ctx.Err())
		}
		if !sawRevoked {
			t.Fatal("expected SSE to emit event: revoked before closing")
		}

		for _, suffix := range []string{"?after=0", "?stream=1&after=0"} {
			fResp, fRaw := h.doRawRequest(http.MethodGet, evPathA+suffix, ck, nil)
			if fResp.StatusCode != wantFollowupStatus {
				t.Fatalf("followup %s status=%d want %d: %s", suffix, fResp.StatusCode, wantFollowupStatus, string(fRaw))
			}
		}
	}

	t.Run("cookie-revoked-mid-stream", func(t *testing.T) {
		ck := h.sessionCookie(h.loginClient("sse-ck-main", mainPass))
		assertCookieSSEStopsWithRevokedNoLeak(t, ck, "secret-after-cookie-revoke", func() {
			if _, err := h.db.Exec(`DELETE FROM iam_sessions WHERE token_hash=$1`, store.TokenDigest(ck.Value)); err != nil {
				t.Fatal(err)
			}
		}, http.StatusUnauthorized)
	})

	t.Run("cookie-expired-mid-stream", func(t *testing.T) {
		ck := h.sessionCookie(h.loginClient("sse-ck-main", mainPass))
		assertCookieSSEStopsWithRevokedNoLeak(t, ck, "secret-after-cookie-expire", func() {
			if _, err := h.db.Exec(`UPDATE iam_sessions SET expires_at=clock_timestamp()-interval '1 second' WHERE token_hash=$1`, store.TokenDigest(ck.Value)); err != nil {
				t.Fatal(err)
			}
		}, http.StatusUnauthorized)
	})

	t.Run("cookie-idle-timeout-mid-stream", func(t *testing.T) {
		ck := h.sessionCookie(h.loginClient("sse-ck-main", mainPass))
		assertCookieSSEStopsWithRevokedNoLeak(t, ck, "secret-after-cookie-idle", func() {
			if _, err := h.db.Exec(`UPDATE iam_sessions SET last_seen_at=clock_timestamp()-interval '60 minutes' WHERE token_hash=$1`, store.TokenDigest(ck.Value)); err != nil {
				t.Fatal(err)
			}
		}, http.StatusUnauthorized)
	})

	t.Run("cookie-membership-revoked-mid-stream", func(t *testing.T) {
		ck := h.sessionCookie(h.loginClient("sse-ck-main", mainPass))
		assertCookieSSEStopsWithRevokedNoLeak(t, ck, "secret-after-cookie-unmember", func() {
			r, b := h.doClient(h.adminCli, http.MethodDelete, "/api/v1/system/environments/main/members/"+uidMain, nil, nil)
			if r.StatusCode != http.StatusOK && r.StatusCode != http.StatusNoContent {
				t.Fatalf("remove cookie member failed: %d %s", r.StatusCode, string(b))
			}
		}, http.StatusNotFound)
	})

	t.Run("cookie-account-disabled-mid-stream", func(t *testing.T) {
		assertCookieSSEStopsWithRevokedNoLeak(t, ckDisable, "secret-after-cookie-disable", func() {
			if _, err := h.db.Exec(`UPDATE iam_users SET account_status='disabled' WHERE id=$1`, uidDisable); err != nil {
				t.Fatal(err)
			}
		}, http.StatusUnauthorized)
	})

	t.Run("cookie-must-change-password-gate-mid-stream", func(t *testing.T) {
		assertCookieSSEStopsWithRevokedNoLeak(t, ckPwd, "secret-after-cookie-pwd-gate", func() {
			if _, err := h.db.Exec(`UPDATE iam_users SET must_change_password=true WHERE id=$1`, uidPwd); err != nil {
				t.Fatal(err)
			}
		}, http.StatusForbidden)
	})
}

func TestReleaseEventsResumeDisconnectAndLastEventIDCompletenessPostgres(t *testing.T) {
	h := newEventsAuthHarness(t)

	_, readerCli, readerCookie := h.createUserAndLogin("evt-resume-u", "续读校验成员", "main", "read")
	readerPAT, _ := h.createPAT(readerCli, "evt-resume-pat")

	// Seed enough events to exceed the 100-item per-batch limit (>115 total events).
	for i := 1; i <= 115; i++ {
		h.insertEvent(h.relA1, "batch-step-"+strconv.Itoa(i))
	}

	evPath := "/api/v1/environments/main/releases/" + h.relA1 + "/events"

	for _, cred := range []struct {
		name    string
		cookie  *http.Cookie
		headers map[string]string
	}{
		{"pat", nil, map[string]string{"Authorization": "Bearer " + readerPAT}},
		{"cookie", readerCookie, nil},
	} {
		t.Run("json-pagination-and-last-event-id/"+cred.name, func(t *testing.T) {
			wantSeqs := h.allEventSeqs(h.relA1)
			var collected []int64
			cursor := "0"
			pages := 0
			for {
				pages++
				hdr := map[string]string{}
				for k, v := range cred.headers {
					hdr[k] = v
				}
				path := evPath + "?after=0"
				if cursor != "0" {
					// Pass Last-Event-ID alongside ?after=0 to prove Last-Event-ID takes precedence!
					hdr["Last-Event-ID"] = cursor
				}
				resp, raw := h.doRawRequest(http.MethodGet, path, cred.cookie, hdr)
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("page %d status=%d want 200: %s", pages, resp.StatusCode, string(raw))
				}
				var feed eventsFeedResp
				if err := json.Unmarshal(raw, &feed); err != nil {
					t.Fatal(err)
				}
				for _, item := range feed.Items {
					seqVal, err := strconv.ParseInt(item.Seq, 10, 64)
					if err != nil {
						t.Fatalf("bad seq %q: %v", item.Seq, err)
					}
					collected = append(collected, seqVal)
				}
				cursor = feed.Next
				if !feed.HasMore {
					if feed.Next != feed.Latest {
						t.Fatalf("final page next=%s != latest=%s", feed.Next, feed.Latest)
					}
					break
				}
				if pages > 10 {
					t.Fatal("pagination did not converge")
				}
			}
			if pages < 2 {
				t.Fatalf("expected >=2 pages for %d events, got %d", len(wantSeqs), pages)
			}
			if !slices.Equal(collected, wantSeqs) {
				t.Fatalf("JSON paginated seqs mismatch: got %d want %d", len(collected), len(wantSeqs))
			}
		})

		t.Run("sse-disconnect-insert-resume-live/"+cred.name, func(t *testing.T) {
			initialCount := len(h.allEventSeqs(h.relA1))
			if initialCount < 110 {
				t.Fatalf("expected >=110 initial events, got %d", initialCount)
			}

			// Phase 1: open SSE, read first 35 events, then disconnect by cancelling context.
			ctx1, cancel1 := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel1()
			resp1, scan1 := openSSEStream(t, ctx1, h.ts.Client(), h.ts.URL+evPath+"?stream=1&after=0", cred.cookie, cred.headers)
			if resp1.StatusCode != http.StatusOK {
				body, _ := io.ReadAll(resp1.Body)
				_ = resp1.Body.Close()
				t.Fatalf("phase 1 SSE status=%d: %s", resp1.StatusCode, string(body))
			}
			var part1 []int64
			for len(part1) < 35 {
				frame, ok := readNextSSEFrame(scan1)
				if !ok || frame.Event != "progress" {
					_ = resp1.Body.Close()
					t.Fatalf("phase 1 ended early at %d: ok=%v frame=%+v", len(part1), ok, frame)
				}
				seqVal, err := strconv.ParseInt(frame.ID, 10, 64)
				if err != nil {
					_ = resp1.Body.Close()
					t.Fatal(err)
				}
				part1 = append(part1, seqVal)
			}
			cancel1()
			_ = resp1.Body.Close()

			// Phase 2: while disconnected, insert 5 new events.
			for i := 1; i <= 5; i++ {
				h.insertEvent(h.relA1, "offline-gap-"+cred.name+"-"+strconv.Itoa(i))
			}
			preLiveCount := len(h.allEventSeqs(h.relA1))

			// Phase 3: reconnect with Last-Event-ID set to last received seq (alongside ?after=0),
			// drain across the 100-item batch boundary, then receive 3 more live-inserted events!
			lastID := strconv.FormatInt(part1[len(part1)-1], 10)
			hdr2 := map[string]string{"Last-Event-ID": lastID}
			for k, v := range cred.headers {
				hdr2[k] = v
			}
			ctx2, cancel2 := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel2()
			resp2, scan2 := openSSEStream(t, ctx2, h.ts.Client(), h.ts.URL+evPath+"?stream=1&after=0", cred.cookie, hdr2)
			defer resp2.Body.Close()
			if resp2.StatusCode != http.StatusOK {
				body, _ := io.ReadAll(resp2.Body)
				t.Fatalf("phase 3 SSE status=%d: %s", resp2.StatusCode, string(body))
			}

			var part2 []int64
			wantBeforeLive := preLiveCount - len(part1)
			for len(part2) < wantBeforeLive {
				frame, ok := readNextSSEFrame(scan2)
				if !ok || frame.Event != "progress" {
					t.Fatalf("phase 3 backlog ended at %d/%d: ok=%v frame=%+v", len(part2), wantBeforeLive, ok, frame)
				}
				seqVal, err := strconv.ParseInt(frame.ID, 10, 64)
				if err != nil {
					t.Fatal(err)
				}
				part2 = append(part2, seqVal)
			}

			// Insert 3 live events while SSE stream is actively open and verify arrival!
			for i := 1; i <= 3; i++ {
				h.insertEvent(h.relA1, "live-tail-"+cred.name+"-"+strconv.Itoa(i))
			}
			for i := 0; i < 3; i++ {
				frame, ok := readNextSSEFrame(scan2)
				if !ok || frame.Event != "progress" {
					t.Fatalf("phase 3 live event %d/3 failed: ok=%v frame=%+v err=%v", i+1, ok, frame, scan2.Err())
				}
				seqVal, err := strconv.ParseInt(frame.ID, 10, 64)
				if err != nil {
					t.Fatal(err)
				}
				part2 = append(part2, seqVal)
			}
			cancel2()

			merged := append(append([]int64{}, part1...), part2...)
			wantAll := h.allEventSeqs(h.relA1)
			for i := 1; i < len(merged); i++ {
				if merged[i] <= merged[i-1] {
					t.Fatalf("duplicate or out-of-order seq at index %d: %d <= %d", i, merged[i], merged[i-1])
				}
			}
			if !slices.Equal(merged, wantAll) {
				t.Fatalf("merged SSE seqs (%d) != DB seqs (%d): no duplicates or omissions allowed", len(merged), len(wantAll))
			}
		})
	}

	// Verify exported legacy ReleaseFeed still rejects invalid/forged session digests cleanly.
	_, _, err := h.srv.ReleaseService().ReleaseFeedForTest(t.Context(), "main", h.relA1, store.TokenDigest("nonexistent"), 0)
	var rerr *httpx.ReleaseError
	if !errors.As(err, &rerr) || (rerr.Status != http.StatusUnauthorized && rerr.Status != http.StatusForbidden) {
		t.Fatalf("legacy ReleaseFeed invalid session err=%v want 401/403 ReleaseError", err)
	}
}
