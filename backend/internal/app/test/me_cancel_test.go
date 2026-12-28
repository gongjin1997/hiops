package app_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"hiops/internal/httpx"
)

// 切换页面时，鉴权可能已经完成，但还没读完当前用户、权限或导航。
func TestCanceledProfileReadsPostgres(t *testing.T) {
	s, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")
	svc := s.IAMService().WithScope(s.DB, false, s.EnvironmentID())
	mux := http.NewServeMux()
	var entered bool
	svc.Routes = httpx.NewRouteRegistry(func(spec httpx.RouteSpec, next http.HandlerFunc) http.HandlerFunc {
		return svc.AuthorizeMiddleware(spec, func(w http.ResponseWriter, r *http.Request) {
			entered = true
			ctx, cancel := context.WithCancel(r.Context())
			cancel()
			next(w, r.WithContext(ctx))
		})
	})
	svc.RegisterRBAC(mux)
	for _, path := range []string{"me", "me/permissions", "me/navigation"} {
		t.Run(path, func(t *testing.T) {
			entered = false
			r := httptest.NewRequest(http.MethodGet, "/api/v1/"+path+"?environment=main", nil)
			r.AddCookie(admin)
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			if !entered || w.Code >= 400 || w.Body.Len() != 0 {
				t.Errorf("取消请求不应生成错误响应或用户数据，entered=%t status=%d bytes=%d", entered, w.Code, w.Body.Len())
			}
			w = httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != http.StatusOK || w.Body.Len() == 0 {
				t.Errorf("正常请求应答缺失，status=%d bytes=%d", w.Code, w.Body.Len())
			}
		})
	}
}
