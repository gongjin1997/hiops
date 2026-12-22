package httpx_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/httpx"
)

type privateError struct{}

func (privateError) Error() string { panic("must not format a private error") }

func TestPublicMessageKeepsDiagnosticsPrivate(t *testing.T) {
	const safe = "预检项不能豁免"
	const fallback = "暂时无法处理"
	for _, tc := range []struct {
		name   string
		err    error
		status int
		want   string
	}{
		{"driver", errors.New("pq: SELECT * FROM hidden_table"), 409, fallback},
		{"file", errors.New("open /private/credentials: permission denied"), 422, fallback},
		{"upstream", errors.New("upstream HTTP 401: secret"), 502, fallback},
		{"formatter", privateError{}, 400, fallback},
		{"wrapped", fmt.Errorf("/private/details: %w", httpx.Rejection(safe)), 422, safe},
		{"business", httpx.Rejection(safe), 409, safe},
		{"with cause", fmt.Errorf("%w: %w", httpx.Rejectf("服务 %s 缺少脚本", "es"), errors.New("open /private/kit: denied")), 422, "服务 es 缺少脚本"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			text := httpx.PublicMessage(w, tc.err, fallback)
			if text != tc.want {
				t.Fatalf("got %q, want %q", text, tc.want)
			}
			httpx.Fail(w, tc.status, text)
			if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.want) {
				t.Fatalf("response: %d %s", w.Code, w.Body)
			}
			if tc.want == fallback && w.Header().Get(httpx.RequestIDHeader) == "" {
				t.Error("missing request id")
			}
			if tc.status == http.StatusBadGateway && strings.Contains(w.Body.String(), "secret") {
				t.Fatal("upstream details leaked")
			}
		})
	}
}
