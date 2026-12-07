package webui

import (
	"bytes"
)

func nativeBusinessEntry(data []byte) []byte {
	// CMDB and application deployment include a cache-busting timestamp.
	data = bytes.ReplaceAll(data, []byte(`"/roma-web/foundation/user/logout?t=".concat((new Date).getTime())`), []byte(`"/api/v1/logout",{method:"POST"}`))
	data = bytes.ReplaceAll(data, []byte(`"/roma-web/foundation/user?t="`), []byte(`"/api/v1/ui/header/user?t="`))
	data = bytes.ReplaceAll(data, []byte(`"/roma-web/foundation/user/logout")`), []byte(`"/api/v1/logout",{method:"POST"})`))
	data = bytes.ReplaceAll(data, []byte(`"/roma-web/foundation/user"`), []byte(`"/api/v1/ui/header/user"`))
	return bytes.ReplaceAll(data, []byte(`"/roma-web-iam/#/login"`), []byte(`"/login"`))
}

// A freshly created environment has no business root. The release assumes the
// first tree item exists and throws before it can display the group table.
func dynamicGroupEntry(data []byte) []byte {
	return bytes.Replace(data, []byte(`0===e.ret&&(L(e.data),S(e.data[0].inst_id)),Gt(e.data[0].inst_id)`),
		[]byte(`0===e.ret&&Array.isArray(e.data)&&(L(e.data),e.data.length?(S(e.data[0].inst_id),Gt(e.data[0].inst_id)):V({ret:0,data:[],pageInfo:{pageNumber:1,pageSize:10,totalSize:0}}))`), 1)
}
