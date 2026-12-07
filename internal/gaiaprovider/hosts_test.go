package gaiaprovider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHostReaderUsesOriginalPerceptionContract(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/api/host" || r.Header.Get("Content-Type") != "application/json" ||
			r.Header.Get("appKey") != "lookup-key" || r.Header.Get("appid") != "test-app" ||
			r.Header.Get("userid") != "local-actor" || r.Header.Get("X-HW-ID") != "test-client" ||
			r.Header.Get("X-HW-APPKEY") != "test-secret" {
			t.Error("incorrect published headers")
			http.Error(w, "invalid request", 400)
			return
		}
		var req map[string]string
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req) != 1 {
			t.Error("incorrect published body")
			http.Error(w, "invalid request", 400)
			return
		}
		switch req["hostname"] {
		case "node-a":
			io.WriteString(w, `{"code":"200","data":{"data":[{"hostname":"node-a","region_code":"CN","cpu_core":4}]}}`)
		case "node-empty":
			io.WriteString(w, `{"code":200,"data":{"data":[]}}`)
		default:
			io.WriteString(w, `{"code":"200","data":{"data":[{"hostname":"other"}]}}`)
		}
	}))
	defer server.Close()
	client := HostReader{URL: server.URL + "/api/host", AppKey: "lookup-key", HWID: "test-client", HWKey: "test-secret"}
	ctx := context.Background()
	row, err := client.Lookup(ctx, "test-app", "local-actor", "node-a")
	if err != nil || row["cpu_core"] != json.Number("4") {
		t.Fatal(row, err)
	}
	if row, err = client.Lookup(ctx, "test-app", "local-actor", "node-empty"); err != nil || row != nil {
		t.Fatal(row, err)
	}
	if row, err = client.Lookup(ctx, "test-app", "local-actor", "node-cross"); err == nil || row != nil {
		t.Fatal(row, err)
	}
}

func TestDecodeHostEnvironmentsRequiresCompleteFixedBindings(t *testing.T) {
	valid := HostReader{URL: "http://127.0.0.1:1/host", AppKey: "fixture-app", HWID: "fixture-id", HWKey: "fixture-key"}
	bindings, err := json.Marshal(map[string]HostReader{"environment-b": valid})
	if err != nil {
		t.Fatal(err)
	}
	result, err := DecodeHostEnvironments(string(bindings))
	if err != nil || result["environment-b"] != valid || result["environment-a"].Available() {
		t.Fatal("exact host environment configuration rejected")
	}
	if _, err := DecodeHostEnvironments(""); err != nil {
		t.Fatal(err)
	}
	if result, err := DecodeHostEnvironments("{}"); err != nil || len(result) != 0 {
		t.Fatal("empty configuration did not disable explicit bindings")
	}
	for _, invalid := range []string{
		"null", "[]", "{\"environment-b\":{}}", "{\" environment-b\":{}}",
		"{\"environment-b\":{\"url\":\"http://127.0.0.1:1/host\"}}",
		"{\"environment-b\":{\"url\":\"http://provider.invalid/host\",\"appKey\":\"fixture-app\",\"hwId\":\"fixture-id\",\"hwKey\":\"fixture-key\"}}",
		"{\"environment-b\":{\"unexpected\":true}}",
	} {
		if result, err := DecodeHostEnvironments(invalid); err == nil || result != nil {
			t.Fatal("invalid environment configuration accepted")
		}
	}
}
