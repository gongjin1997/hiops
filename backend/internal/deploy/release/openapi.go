package release

import (
	"hiops/internal/openapi"
)

func init() {
	openapi.RegisterFragment(openapi.Fragment{
		Name: "release_api_v1",
		Operations: map[string]openapi.OperationOverride{
			"POST /environments/{environment}/artifacts/register":           {SuccessStatus: "201"},
			"POST /environments/{environment}/artifacts":                    {SuccessStatus: "201"},
			"GET /environments/{environment}/artifacts/{artifact}/download": {SuccessMediaTypes: []string{"application/octet-stream"}},
			"POST /environments/{environment}/releases": {
				AdditionalSuccess: []string{"200"}, QueryParameters: []map[string]any{openapi.RequestKey(false)},
				SuccessStatus: "201",
			},
			"POST /environments/{environment}/releases/{release}/retry": {
				SuccessStatus: "201", AdditionalSuccess: []string{"200"}, QueryParameters: []map[string]any{openapi.RequestKey(false)},
			},
			"POST /environments/{environment}/releases/{release}/rollback": {
				SuccessStatus: "201", AdditionalSuccess: []string{"200"}, QueryParameters: []map[string]any{openapi.RequestKey(false)},
			},
			"GET /environments/{environment}/releases/{release}/events": {
				Summary:           "获取软件发布事件列表或事件流",
				SuccessMediaTypes: []string{"application/json", "text/event-stream"},
				ResponseTypes:     []any{ReleaseEventBatch{}},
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
			"POST /environments/{environment}/nodes": {SuccessStatus: "201"},
		},
	})
}
