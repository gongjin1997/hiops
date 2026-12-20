package configcenter_test

import (
	"crypto/rand"
	"net/http"
	"testing"

	"hiops/internal/testkit/sampleproduct"
)

func TestItemRevisionRejectsStaleDraftPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	path := "/api/v1/environments/" + h.EnvID + "/config-center/items"
	key := "p610-1221.secret.token"
	body := map[string]any{"key": key, "sensitive": true, "secretValue": rand.Text()}
	var item struct{ ID string }
	h.API(http.MethodPost, path, body, 201, &item)
	read := func(want int, description string) {
		t.Helper()
		var page struct {
			Items []struct {
				ID, Value, Description string
				HasValue               bool
				Revision               int
			}
		}
		h.API(http.MethodGet, path, nil, 200, &page)
		for _, r := range page.Items {
			if r.ID == item.ID {
				if r.Revision != want || r.Description != description || r.Value != "" || !r.HasValue {
					t.Fatalf("wrong state at revision %d", want)
				}
				return
			}
		}
		t.Fatal("missing item")
	}
	put := func(match string, want int) {
		t.Helper()
		res := h.DoRaw(http.MethodPut, path+"/"+item.ID, body, map[string]string{"If-Match": match})
		defer res.Body.Close()
		if res.StatusCode != want {
			t.Fatalf("expected %d got %d", want, res.StatusCode)
		}
	}
	read(1, "")
	delete(body, "secretValue")
	body["description"] = "仅改说明"
	put(`"1"`, 200)
	read(2, "仅改说明")
	body["description"] = "旧稿"
	put(`"1"`, 409)
	body["secretValue"] = rand.Text()
	put(`"1"`, 409)
	put("*", 409)
	read(2, "仅改说明")
	body["description"] = "替换"
	put(`"2"`, 200)
	read(3, "替换")
}
