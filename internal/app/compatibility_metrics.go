package app

import (
	"hiops/internal/recordformat"
	"net/http"
	"strings"
	"sync"
	"time"

	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/node"
)

// These counters describe attempts at this Web process, including rejected
// requests. Neither actors nor raw paths, header values or bodies are kept.
type CompatibilityTraffic struct {
	Since      time.Time              `json:"since" label:"本进程观察起点"`
	ObservedAt time.Time              `json:"observedAt" label:"查询时间"`
	Items      []CompatibilityCounter `json:"items" label:"按兼容入口统计的请求次数，含未通过的请求"`
}

type CompatibilityCounter struct {
	Family   string     `json:"family" label:"兼容入口类别"`
	Requests uint64     `json:"requests" label:"请求次数"`
	LastAt   *time.Time `json:"lastAt,omitempty" label:"最近请求时间"`
}

type compatibilityWindow struct {
	mu    sync.Mutex
	since time.Time
	items []CompatibilityCounter
}

func (s *Server) registerCompatibilityWindow(m *http.ServeMux) *compatibilityWindow {
	window := &compatibilityWindow{since: time.Now().UTC()}
	for _, family := range []string{"agent", "apiAlias", "projectsAlias", "deliveryTrack1", "archiveImage", "saltHistory", "connection", "salt", "portal", "other"} {
		window.items = append(window.items, CompatibilityCounter{Family: family})
	}
	httpx.RegisterAPI(m, s.routes, httpx.RouteSpec{Method: "GET", Pattern: "/system/metrics/compatibility", Permission: perm.PermSystemEnvironmentRead, Scope: httpx.ScopePlatform, Tag: "observe", OperationID: "getCompatibilityTraffic", Summary: "查询本 Web 进程收到的旧入口请求，包含拒绝与未匹配请求", Response: CompatibilityTraffic{}}, func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.IAMService().Actor(w, r); !ok {
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		window.mu.Lock()
		snapshot := CompatibilityTraffic{Since: window.since, ObservedAt: time.Now().UTC(), Items: append([]CompatibilityCounter(nil), window.items...)}
		window.mu.Unlock()
		httpx.WriteJSON(w, 200, snapshot)
	})
	return window
}

func (w *compatibilityWindow) observe(path string) {
	family := compatibilityFamily(path)
	if family == "" {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for i := range w.items {
		if w.items[i].Family == family {
			now := time.Now().UTC()
			w.items[i].Requests++
			w.items[i].LastAt = &now
			return
		}
	}
}

// retiredPath recognizes the namespace recorded in v1 release receipts.
// The normalized route is used for metrics only, never for dispatch.
func retiredPath(path string) (string, bool) {
	if !strings.HasPrefix(path, "/") {
		return "", false
	}
	segment, suffix, _ := strings.Cut(path[1:], "/")
	namespace := recordformat.V1().Receipt.Provider
	if segment == namespace || strings.TrimSuffix(segment, "-dev") == namespace {
		return suffix, true
	}
	return "", false
}

// retiredSaltAPI is gone. Requests to it are still counted, so an operator can
// find the systems that have to move to the host job API.
const retiredSaltAPI = httpx.LegacyPrefix + "/opsSalt/api/salt"

func compatibilityFamily(path string) string {
	if suffix, ok := retiredPath(path); ok {
		path = httpx.LegacyPrefix + "/" + suffix
	}
	switch {
	case strings.HasPrefix(path, legacyAgentPrefix+"/"):
		return "agent"
	case strings.HasPrefix(path, legacyAPIV1Prefix+"/"):
		return "apiAlias"
	case strings.HasPrefix(path, httpx.APIV1Prefix+"/projects/"):
		return "projectsAlias"
	case path == wire.Prefix || strings.HasPrefix(path, wire.Prefix+"/"):
		return "deliveryTrack1"
	case path == wire.RuleFoundationPrefix+"uploadImage":
		return "archiveImage"
	case path == wire.FoundationAPI+"basicom/job/log":
		return "saltHistory"
	case path == node.OriginalConnection:
		return "connection"
	case path == retiredSaltAPI || path == retiredSaltAPI+"/login":
		return "salt"
	case path == httpx.APIV1Prefix+"/ui/header/user" || path == httpx.APIV1Prefix+"/ui/header/apps" || path == "/healthy":
		return "portal"
	case path == httpx.LegacyPrefix || strings.HasPrefix(path, httpx.LegacyPrefix+"/"):
		return "other"
	default:
		return ""
	}
}
