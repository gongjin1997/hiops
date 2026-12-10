package objectstore_test

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"fmt"
	"hiops/internal/objectstore"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCopyObjectAtVersionSignedReceipts(t *testing.T) {
	const sourceHeader = "/src/%E7%89%88%E6%9C%AC%20+%25/%E5%86%B2%E5%8D%B0.tar"
	for _, tc := range []struct {
		name   string
		status int
		xml    string
		want   error
	}{
		{"proper XML", 200, "<CopyObjectResult><ETag>&quot;good&quot;</ETag></CopyObjectResult>", nil},
		{"embedded error", 200, "<Error><Code>AccessDenied</Code><Message>private</Message></Error>", objectstore.ErrObjectCopyRejected},
		{"embedded conflict", 200, "<Error><Code>PreconditionFailed</Code></Error>", objectstore.ErrObjectVersionChanged},
		{"bad condition", 412, "", objectstore.ErrObjectVersionChanged},
		{"invalid receipt", 200, "", objectstore.ErrObjectCopyUnconfirmed},
		{"unsupported server", 501, "<Error><Code>NotImplemented</Code></Error>", objectstore.ErrObjectConditionUnsupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "PUT" || r.URL.EscapedPath() != "/dst/out/%E5%AD%97%20+%25.tar" ||
					r.ContentLength != 0 || r.Header.Get("If-Match") != "\"target\"" || r.Header.Get("If-None-Match") != "" ||
					r.Header.Get("x-amz-copy-source") != sourceHeader || r.Header.Get("x-amz-copy-source-if-match") != "\"source\"" {
					t.Error("unexpected request")
				}
				mac := hmac.New(sha1.New, []byte("synthetic-secret"))
				fmt.Fprintf(mac, "PUT\n\n\n%s\nx-amz-copy-source:%s\nx-amz-copy-source-if-match:\"source\"\n%s", r.Header.Get("Date"), sourceHeader, r.URL.EscapedPath())
				if r.Header.Get("Authorization") != "AWS fixture:"+base64.StdEncoding.EncodeToString(mac.Sum(nil)) {
					t.Error("copy headers missing from signature")
				}
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprint(w, tc.xml)
			}))
			defer server.Close()
			store := objectstore.ObjectStore{Endpoint: server.URL, AccessKey: "fixture", SecretKey: "synthetic-secret"}
			err := store.CopyObjectAtVersion(t.Context(), "src", "版本 +%/冲印.tar", "dst", "out/字 +%.tar", "\"source\"", objectstore.ObjectVersion{Exists: true, ETag: "\"target\""})
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v want %v", err, tc.want)
			}
		})
	}
}
