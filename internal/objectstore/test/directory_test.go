package objectstore_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"hiops/internal/objectstore"
)

func TestListDirectoryFollowsPages(t *testing.T) {
	pages := map[string]string{
		"": `<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>second</NextContinuationToken>
 <CommonPrefixes><Prefix>templates/nested/</Prefix></CommonPrefixes>
 <Contents><Key>templates/</Key><LastModified>2026-11-30T03:30:00Z</LastModified></Contents>
 <Contents><Key>templates/a.yml</Key><LastModified>2026-11-30T03:30:00Z</LastModified></Contents></ListBucketResult>`,
		"second": `<ListBucketResult><IsTruncated>false</IsTruncated>
 <Contents><Key>templates/b.xlsx</Key><LastModified>2026-11-30T03:30:00Z</LastModified></Contents></ListBucketResult>`,
	}
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != http.MethodGet || strings.Trim(r.URL.Path, "/") != "fixture-source" ||
			q.Get("list-type") != "2" || q.Get("delimiter") != "/" || q.Get("prefix") != "templates/" {
			t.Errorf("unexpected listing request: %s %s", r.Method, r.URL)
		}
		_, _ = io.WriteString(w, pages[q.Get("continuation-token")])
	}))
	defer remote.Close()
	store := objectstore.ObjectStore{Endpoint: remote.URL, DefaultBucket: "fixture-target", AccessKey: "fixture-key", SecretKey: "fixture-only"}
	got, err := store.ListDirectory(t.Context(), "fixture-source", "templates/")
	modified := time.Date(2026, 11, 30, 3, 30, 0, 0, time.UTC)
	want := []objectstore.DirectoryEntry{
		{Key: "templates/nested/", Folder: true},
		{Key: "templates/a.yml", Modified: modified},
		{Key: "templates/b.xlsx", Modified: modified},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("listed %+v, %v", got, err)
	}
}

func TestListDirectoryRejectsBrokenListings(t *testing.T) {
	for _, test := range []struct {
		name, body string
		status     int
	}{
		{"denied", `<Error><Code>AccessDenied</Code></Error>`, 403},
		{"not xml", `gateway timeout`, 200},
		{"incomplete", `<ListBucketResult/>`, 200},
		{"key outside the prefix", `<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>unrelated/file</Key></Contents></ListBucketResult>`, 200},
		{"folder outside the prefix", `<ListBucketResult><IsTruncated>false</IsTruncated><CommonPrefixes><Prefix>unrelated/</Prefix></CommonPrefixes></ListBucketResult>`, 200},
		{"repeated page", `<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>same</NextContinuationToken></ListBucketResult>`, 200},
	} {
		t.Run(test.name, func(t *testing.T) {
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(test.status)
				_, _ = io.WriteString(w, test.body)
			}))
			defer remote.Close()
			store := objectstore.ObjectStore{Endpoint: remote.URL, DefaultBucket: "fixture-source", AccessKey: "fixture-key", SecretKey: "fixture-only"}
			if got, err := store.ListDirectory(t.Context(), "", "templates/"); err == nil || len(got) != 0 {
				t.Fatalf("listed %+v, %v", got, err)
			}
		})
	}
}
