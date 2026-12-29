package release

import (
	"sync"

	"hiops/internal/openapi"
)

func init() {
	schemas := map[string]any{}
	reflected := openapi.NewReflector(schemas)
	reflected.Schema(struct {
		ReleaseCreate ReleaseCreateRequest
		ReleaseAction ReleaseActionConfirmRequest
		NodeCreate    ReleaseNodeCreateRequest
		ConfigCreate  ReleaseConfigCreateRequest
		ConfigUpdate  ReleaseConfigUpdateRequest
	}{})
	openapi.RegisterFragment(openapi.Fragment{
		Name: "release_api_v1", Reflected: reflected,
		Schemas: schemas,
		Operations: map[string]openapi.OperationOverride{
			"GET /environments/{environment}/releases": {QueryParameters: []map[string]any{
				openapi.StringParameter("query", "before", "上一页的 next", false),
				openapi.StringParameter("query", "status", "queued、running、cancelled、failed 或 succeeded", false),
				openapi.StringParameter("query", "application", "应用标识", false),
				openapi.StringParameter("query", "q", "检索词", false),
				{"name": "limit", "in": "query", "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": 200, "default": 200}},
			}},
			"POST /environments/{environment}/artifacts":                    {SuccessStatus: "201"},
			"GET /environments/{environment}/artifacts/{artifact}/download": {SuccessMediaTypes: []string{"application/octet-stream"}},
			"POST /environments/{environment}/releases": {
				AdditionalSuccess: []string{"200"}, QueryParameters: []map[string]any{openapi.RequestKey(false)},
				RequestSchema: "ReleaseCreateRequest",
				SuccessStatus: "201",
			},
			"POST /environments/{environment}/releases/{release}/retry": {
				RequestSchema: "ReleaseActionConfirmRequest",
				SuccessStatus: "201", AdditionalSuccess: []string{"200"}, QueryParameters: []map[string]any{openapi.RequestKey(false)},
			},
			"POST /environments/{environment}/releases/{release}/rollback": {
				RequestSchema: "ReleaseActionConfirmRequest",
				SuccessStatus: "201", AdditionalSuccess: []string{"200"}, QueryParameters: []map[string]any{openapi.RequestKey(false)},
			},
			"GET /environments/{environment}/releases/{release}/events": {
				Summary:           "获取软件发布事件列表或事件流",
				SuccessMediaTypes: []string{"application/json", "text/event-stream"},
				ResponseTypes: []any{struct {
					Items   []ReleaseEvent `json:"items"`
					Next    string         `json:"next"`
					Latest  string         `json:"latest"`
					HasMore bool           `json:"hasMore"`
				}{}},
				QueryParameters: []map[string]any{
					openapi.StringParameter("query", "stream", "为 1 时返回事件流，否则返回 JSON 分页", false),
					openapi.StringParameter("header", "Last-Event-ID", "从该事件后继续，优先于 after", false),
					openapi.StringParameter("query", "after", "上次接收的事件编号", false),
				},
			},
			"GET /environments/{environment}/nodes": {QueryParameters: []map[string]any{
				openapi.StringParameter("query", "nodeId", "只查指定节点及其关联主机，与应用筛选互斥", false),
				openapi.StringParameter("query", "application", "附带该应用的安装状态，与节点筛选互斥", false),
			}},
			"POST /environments/{environment}/nodes": {
				RequestSchema: "ReleaseNodeCreateRequest",
				SuccessStatus: "201",
			},
			"GET /environments/{environment}/configs": {QueryParameters: []map[string]any{
				openapi.StringParameter("query", "application", "只返回绑定指定应用的配置文件", false),
				openapi.StringParameter("query", "revisions", "留空只列当前修订，all 列全部修订，均不含正文", false),
			}},
			"GET /environments/{environment}/configs/{config}/versions": {QueryParameters: []map[string]any{
				openapi.StringParameter("query", "application", "只查看绑定指定应用的文件", false),
			}},
			"POST /environments/{environment}/configs": {
				RequestSchema: "ReleaseConfigCreateRequest",
				SuccessStatus: "201",
			},
			"PUT /environments/{environment}/configs/{config}": {
				RequestSchema: "ReleaseConfigUpdateRequest",
			},
		},
	})
}

type downloadConcurrencyTracker struct {
	mu     sync.Mutex
	active map[string]int
}

func (t *downloadConcurrencyTracker) acquire(releaseID string, limit int) bool {
	if limit <= 0 {
		return true
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.active == nil {
		t.active = map[string]int{}
	}
	if t.active[releaseID] >= limit {
		return false
	}
	t.active[releaseID]++
	return true
}

func (t *downloadConcurrencyTracker) release(releaseID string, limit int) {
	if limit <= 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if cur := t.active[releaseID]; cur > 1 {
		t.active[releaseID] = cur - 1
	} else {
		delete(t.active, releaseID)
	}
}
