package webui

import (
	"bytes"
)

func nativeBusinessEntry(data []byte) []byte {
	// CMDB and application deployment include a cache-busting timestamp.
	data = bytes.ReplaceAll(data, []byte(`"/roma-web/foundation/user/logout?t=".concat((new Date).getTime())`), []byte(`"/liveops/api/v1/logout",{method:"POST"}`))
	data = bytes.ReplaceAll(data, []byte(`"/roma-web/foundation/user?t="`), []byte(`"/liveops/api/v1/ui/header/user?t="`))
	data = bytes.ReplaceAll(data, []byte(`"/roma-web/foundation/user/logout")`), []byte(`"/liveops/api/v1/logout",{method:"POST"})`))
	data = bytes.ReplaceAll(data, []byte(`"/roma-web/foundation/user"`), []byte(`"/liveops/api/v1/ui/header/user"`))
	return bytes.ReplaceAll(data, []byte(`"/roma-web-iam/#/login"`), []byte(`"/liveops/login"`))
}

// A freshly created environment has no business root. The release assumes the
// first tree item exists and throws before it can display the group table.
// Volume metadata is an administrator-managed catalog and can be empty.
func resourceInitEntry(data []byte) []byte {
	return bytes.Replace(data,
		[]byte(`Object.values(e.data),a=t&&t.find(function(e){return"volume"===e.sourceObj.data}),n=Object(j["f"])(a.childs,"volume_type")`),
		[]byte(`Object.values(e.data||{}),a=t.find(function(e){return e&&e.sourceObj&&"volume"===e.sourceObj.data}),n=a&&a.childs?Object(j["f"])(a.childs,"volume_type"):[]`), 1)
}

func dynamicGroupEntry(data []byte) []byte {
	return bytes.Replace(data, []byte(`0===e.ret&&(L(e.data),S(e.data[0].inst_id)),Gt(e.data[0].inst_id)`),
		[]byte(`0===e.ret&&Array.isArray(e.data)&&(L(e.data),e.data.length?(S(e.data[0].inst_id),Gt(e.data[0].inst_id)):V({ret:0,data:[],pageInfo:{pageNumber:1,pageSize:10,totalSize:0}}))`), 1)
}

// The ECR fields identify the remote cloud account and its resource scope.
// Use adjacent field keys to keep the change local to the ECR form.
func ecrScopeLabels(data []byte) []byte {
	data = bytes.Replace(data, []byte(`{key:"accountId",label:"\u6839\u8d26\u6237\u4e0d\u80fd\u4e3a\u7a7a"},{key:"projectId",label:"\u9879\u76eeID\u4e0d\u80fd\u4e3a\u7a7a"},{key:"repoName",`),
		[]byte(`{key:"accountId",label:"云账号 ID 不能为空"},{key:"projectId",label:"云资源范围 ID 不能为空"},{key:"repoName",`), 1)
	return bytes.Replace(data, []byte(`{key:"accountId",value:"\u6839\u8d26\u6237",required:!0},{key:"projectId",value:"\u9879\u76eeID",required:!0},{key:"repoName",`),
		[]byte(`{key:"accountId",value:"云账号 ID",required:!0},{key:"projectId",value:"云资源范围 ID",required:!0},{key:"repoName",`), 1)
}
