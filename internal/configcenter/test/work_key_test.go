package configcenter_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPasswordConfigRequiresUsableWorkKey(t *testing.T) {
	db := temporaryDB(t)
	ctx := t.Context()
	value := "synthetic-value"
	input := document{"labelName": "startup_key_test", "attribute": "", "configs": []document{
		{"key": "ordinary", "name": "Regular", "type": "string", "value": "ordinary"},
		{"key": "protected", "name": "Protected", "type": "pwd", "value": value},
	}}
	for _, key := range []string{"", "invalid"} {
		mux := http.NewServeMux()
		Register(mux, db, nil, Options{WorkKey: key})
		server := httptest.NewServer(mux)
		code, body := fetch(t, server.URL, http.MethodPost, ManagerPrefix+"/addLabelConfig", input, true)
		server.Close()
		if code != http.StatusOK || object(body)["code"] != "201" || strings.Contains(string(compact(body)), value) {
			t.Fatalf("unexpected password write result %d %v", code, body)
		}
		var count int
		if err := db.QueryRowContext(ctx, "SELECT (SELECT count(*) FROM config_labels)+(SELECT count(*) FROM config_items)").Scan(&count); err != nil || count != 0 {
			t.Fatalf("password write did not roll back the complete label and parameter batch: %d %v", count, err)
		}
	}

	mux := http.NewServeMux()
	Register(mux, db, nil, Options{WorkKey: "0123456789abcdef"})
	server := httptest.NewServer(mux)
	defer server.Close()
	code, body := fetch(t, server.URL, http.MethodPost, ManagerPrefix+"/addLabelConfig", input, true)
	if code != http.StatusOK || object(body)["code"] != "200" {
		t.Fatalf("valid key rejected: %d %v", code, body)
	}
	var cipher string
	if err := db.QueryRowContext(ctx, "SELECT payload->>'value' FROM config_items WHERE payload->>'key'='protected'").Scan(&cipher); err != nil || !strings.HasPrefix(cipher, encryptedPrefix) || strings.Contains(cipher, value) {
		t.Fatalf("password was not written as ciphertext: %v", err)
	}
}
