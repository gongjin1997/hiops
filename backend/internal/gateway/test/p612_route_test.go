package gateway_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
)

func TestP612SelectedRouterAndDefaultPG16(t *testing.T) {
	h := newP612Harness(t)
	const root = "/api/v1/environments/main/gateway/"
	createRouter := func(name, prefix string) string {
		t.Helper()
		code, raw := h.doJSON("POST", root+"routers", map[string]any{"name": name, "urlType": "https", "domainName": h.upstreamHostPort() + prefix, "isDefault": true}, nil)
		var router struct{ ID string }
		if code != http.StatusCreated || json.Unmarshal(raw, &router) != nil || router.ID == "" {
			t.Fatalf("router: HTTP %d", code)
		}
		return router.ID
	}
	createRule := func(t *testing.T, name, router, alias string, want int) string {
		t.Helper()
		code, raw := h.doJSON("POST", root+"rules", map[string]any{
			"name": name, "routerId": router, "service": alias, "method": "GET", "path": "/v1/report", "enabled": true, "isLimit": false, "strictQueryKeys": false,
			"parameters": []map[string]string{{"type": "query", "source": "city", "targetIn": "query", "target": "region"}, {"type": "static", "targetIn": "query", "target": "fixed", "value": "constant"}},
		}, nil)
		if code != want {
			t.Fatalf("rule %s: HTTP %d want %d", name, code, want)
		}
		if want == 422 {
			return ""
		}
		var ref struct{ ID string }
		if json.Unmarshal(raw, &ref) != nil || ref.ID == "" {
			t.Fatal("missing rule id")
		}
		return ref.ID
	}
	invoke := func(t *testing.T, ref, wantPath string) {
		t.Helper()
		h.resetHits()
		code, _ := h.doJSON("GET", root+"invoke/"+ref+"?city=first&city=&city=last", nil, nil)
		if code != 200 || h.hitCount() != 1 {
			t.Fatalf("invoke: HTTP %d hits=%d", code, h.hitCount())
		}
		hit := h.lastHit()
		if hit.Path != wantPath || !slices.Equal(hit.Query["region"], []string{"first", "", "last"}) || hit.Query.Get("fixed") != "constant" || hit.Headers.Get("X-Relay-Call") == "" {
			t.Fatal("forwarded path, query or correlation mismatch")
		}
	}
	createRule(t, "缺省未登记", "default", "", 422)
	pinned := createRouter("原路由", "/alpha")
	t.Run("combined", func(t *testing.T) {
		id := createRule(t, "明确绑定", pinned, "demo68", 200)
		invoke(t, id, "/alpha/v1/report")
		// A second registration of the same origin cannot override a disabled binding.
		if _, err := h.db.Exec(`UPDATE gateway_upstreams SET enabled=false WHERE alias='demo68'`); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if _, err := h.db.Exec(`UPDATE gateway_upstreams SET enabled=true WHERE alias='demo68'`); err != nil {
				t.Error(err)
			}
		})
		code, _ := h.doJSON("POST", root+"upstreams", map[string]any{"alias": "sameorigin", "name": "同址服务", "baseUrl": h.upstream.URL, "enabled": true}, nil)
		if code != http.StatusCreated {
			t.Fatalf("second registration: HTTP %d", code)
		}
		h.resetHits()
		code, raw := h.doJSON("GET", root+"invoke/"+id, nil, nil)
		if code != http.StatusServiceUnavailable || h.hitCount() != 0 || p612Message(raw) != "上游服务 demo68 未登记或已停用" {
			t.Fatalf("disabled binding: HTTP %d hits=%d %s", code, h.hitCount(), raw)
		}
	})
	t.Run("default", func(t *testing.T) {
		id := createRule(t, "默认引用", "default", "", 200)
		invoke(t, id, "/alpha/v1/report")
		current := createRouter("新路由", "/beta")
		invoke(t, id, "/beta/v1/report")
		fixed := createRule(t, "固定引用", pinned, "", 200)
		invoke(t, fixed, "/alpha/v1/report")
		if code, _ := h.doJSON("DELETE", root+"routers/"+pinned, nil, nil); code != http.StatusConflict {
			t.Fatalf("delete pinned router HTTP %d", code)
		}
		// The new default has no direct reference. Dynamic followers still need it.
		for _, method := range []string{"DELETE", "PUT"} {
			var input any
			if method == "PUT" {
				input = map[string]any{"name": "新路由", "urlType": "https", "domainName": h.upstreamHostPort() + "/beta", "isDefault": false}
			}
			code, raw := h.doJSON(method, root+"routers/"+current, input, nil)
			if code != http.StatusConflict || p612Message(raw) != "有接口正在跟随默认路由，请先将其他路由设为默认" {
				t.Fatalf("%s default: HTTP %d %s", method, code, raw)
			}
			invoke(t, id, "/beta/v1/report")
		}
		createRouter("替代路由", "/gamma")
		if code, _ := h.doJSON("DELETE", root+"routers/"+current, nil, nil); code != http.StatusOK {
			t.Fatalf("delete replaced default HTTP %d", code)
		}
		invoke(t, id, "/gamma/v1/report")
		invoke(t, fixed, "/alpha/v1/report")
	})
	t.Run("unregistered router address", func(t *testing.T) {
		// A router may point anywhere at save time; forwarding still only
		// reaches registered upstreams, and the refusal names the fix.
		code, raw := h.doJSON("POST", root+"routers", map[string]any{"name": "未登记地址", "urlType": "https", "domainName": "unregistered.invalid", "isDefault": false}, nil)
		var router struct{ ID string }
		if code != http.StatusCreated || json.Unmarshal(raw, &router) != nil || router.ID == "" {
			t.Fatalf("router: HTTP %d", code)
		}
		id := createRule(t, "未登记路由", router.ID, "", 200)
		h.resetHits()
		code, raw = h.doJSON("GET", root+"invoke/"+id, nil, nil)
		if code != http.StatusServiceUnavailable || h.hitCount() != 0 || p612Message(raw) != "转发地址不在已登记的上游服务下，需先在上游服务里登记" {
			t.Fatalf("unregistered router: HTTP %d hits=%d %s", code, h.hitCount(), raw)
		}
	})
}

func p612Message(raw []byte) string {
	var body struct {
		Error struct{ Message string } `json:"error"`
	}
	_ = json.Unmarshal(raw, &body)
	return body.Error.Message
}
