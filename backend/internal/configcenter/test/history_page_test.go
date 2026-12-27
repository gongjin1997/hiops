package configcenter_test

import (
	"net/http"
	"strconv"
	"testing"

	"hiops/internal/testkit/sampleproduct"
)

func TestConfigHistoryPagePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	id := itemWrite(t, h, "", document{"key": "page.key", "value": "v1"}, true)
	url := itemPath(h.EnvID) + "/" + id + "/history"
	if _, err := db.ExecContext(t.Context(), `INSERT INTO config_item_histories(environment_id,conf_id,revision,body,actor)
 SELECT environment_id,conf_id,n,body,actor FROM config_item_histories CROSS JOIN generate_series(2,125) n
 WHERE environment_id=$1 AND conf_id=$2 AND revision=1`, h.EnvID, id); err != nil {
		t.Fatal(err)
	}

	type page struct {
		Items []struct {
			Revision int
			Body     struct {
				Value     string
				Sensitive bool
			}
		}
		NextCursor string
	}
	read := func(query string) page {
		t.Helper()
		var out page
		itemRequest(t, h, http.MethodGet, url+query, nil, 200, &out)
		return out
	}
	want := 125
	cursor := ""
	for i := 0; i < 8; i++ {
		query := "?limit=17"
		if cursor != "" {
			query += "&before=" + cursor
		}
		p := read(query)
		if len(p.Items) != min(17, want) {
			t.Fatalf("page %d got %d rows, want %d", i, len(p.Items), min(17, want))
		}
		for _, item := range p.Items {
			if item.Revision != want || item.Body.Sensitive || item.Body.Value != "v1" {
				t.Fatalf("revision mismatch at %d", want)
			}
			want--
		}
		if want > 0 && p.NextCursor != strconv.Itoa(want+1) || want == 0 && p.NextCursor != "" {
			t.Fatalf("page %d: incorrect cursor %q", i, p.NextCursor)
		}
		cursor = p.NextCursor
		if i == 0 {
			// A save while looking at older revisions must not shift page boundaries.
			itemWrite(t, h, id, document{"key": "page.key", "value": "v2"}, true)
		}
	}
	if want != 0 {
		t.Fatalf("missed %d revisions", want)
	}
	p := read("")
	if len(p.Items) != 20 || p.Items[0].Revision != 126 || p.Items[0].Body.Value != "v2" {
		t.Fatal("wrong latest revision or default page size")
	}
	if p := read("?before=1"); p.Items == nil || len(p.Items) > 0 || p.NextCursor != "" {
		t.Fatal("expected empty end page")
	}
	for _, query := range []string{"?before=-1", "?before=0", "?before=abc", "?before=2147483648", "?before=2&before=3", "?limit=-1", "?limit=201", "?limit=2&limit=3", "?limit=10&page=2"} {
		itemRequest(t, h, http.MethodGet, url+query, nil, http.StatusBadRequest, nil)
	}
	itemRequest(t, h, http.MethodDelete, itemPath(h.EnvID)+"/"+id, nil, 200, nil)
	p = read("?limit=1&before=2")
	if len(p.Items) != 1 || !p.Items[0].Body.Sensitive || p.Items[0].Body.Value != "已设置" {
		t.Fatal("orphan history must be masked on older pages")
	}
}
