package webui

import (
	"bytes"
	"errors"
)

// Only the operation column in each pinned release chunk is adapted. The
// published page still owns its row selection, other actions and refresh.
func roleControlColumn(role string) func([]byte) ([]byte, error) {
	return func(data []byte) ([]byte, error) {
		var column, render, control string
		switch role {
		case "agent":
			// The ID parameter e in the row renderer shadows the outer reload ref.
			alias := []byte(`,ie=[{title:"\u4e3b\u673a\u540d\u79f0",dataIndex:"hostName"`)
			if bytes.Count(data, alias) != 1 {
				return nil, errors.New("Agent 列表刷新入口不匹配")
			}
			data = bytes.Replace(data, alias, append([]byte(`,reloadLiveOpsRoleRows=function(){e.current()}`), alias...), 1)
			column = `dataIndex:"agentId",width:160,render:`
			install := []byte(`,m.a.createElement(c["a"],{disabled:r,type:"link",onClick:function(){return ae(t)}},"\u5b89\u88c5"),m.a.createElement(o["a"],{title:"\u786e\u8ba4\u5378\u8f7d\u5f53\u524d\u8282\u70b9\uff1f",onConfirm:function(){return ne(e)},okText:"\u786e\u8ba4",cancelText:"\u53d6\u6d88",disabled:!r},m.a.createElement(c["a"],{disabled:!r,key:"agent",type:"link"},"\u5378\u8f7d"))`)
			if bytes.Count(data, install) != 1 {
				return nil, errors.New("Agent 旧安装维护入口不匹配")
			}
			// Move the historical controls behind an explicit site registration.
			oldControls := string(install[1:])
			data = bytes.Replace(data, install, []byte(`,m.a.createElement("span",null)`), 1)
			render = `return m.a.createElement("div",{className:KE.a.operationSty},m.a.createElement("span",null)`
			control = `m.a.createElement(window.LiveOpsRoleAction,{react:m.a,button:c["a"],role:"agent",directory:e,row:t,refresh:reloadLiveOpsRoleRows}),m.a.createElement(window.LiveOpsAgentMaintenance,{react:m.a,button:c["a"],directory:e,row:t,refresh:reloadLiveOpsRoleRows,legacy:function(){return m.a.createElement(m.a.Fragment,null,` + oldControls + `);}}),`
		case "master":
			column = `dataIndex:"masterId",width:150,render:`
			render = `return b.a.createElement("div",{className:M.a.operationSty},b.a.createElement(l["a"],{disabled:n||r,type:"link",onClick:function(){return ue(t)}}`
			control = `b.a.createElement(window.LiveOpsRoleAction,{react:b.a,button:l["a"],role:"master",directory:e,row:t,foreign:n,refresh:ae}),`
		case "router":
			column = `dataIndex:"routerId",width:150,render:`
			render = `return b.a.createElement("div",{className:E.a.operationSty},b.a.createElement(l["a"],{disabled:n||r,type:"link",onClick:function(){return oe(t)}}`
			control = `b.a.createElement(window.LiveOpsRoleAction,{react:b.a,button:l["a"],role:"router",directory:e,row:t,foreign:n,refresh:ee}),`
		default:
			return nil, errors.New("无效的节点角色")
		}
		if bytes.Count(data, []byte(column)) != 1 || bytes.Count(data, []byte(render)) != 1 {
			return nil, errors.New("节点角色列表操作栏不匹配")
		}
		data = bytes.Replace(data, []byte(column), []byte("dataIndex:\""+role+"Id\",width:220,render:"), 1)
		pos := bytes.Index([]byte(render), []byte("operationSty},")) + len("operationSty},")
		return directoryObservationHandlers(role, bytes.Replace(data, []byte(render), []byte(render[:pos]+control+render[pos:]), 1))
	}
}

func roleControlPage(data []byte) ([]byte, error) {
	closing := []byte("</head>")
	if bytes.Count(data, closing) != 1 {
		return nil, errors.New("节点目录页面入口不匹配")
	}
	return bytes.Replace(data, closing, []byte(`<link rel="stylesheet" href="/liveops/role-controls.css"><script src="/liveops/role-controls.js"></script><script src="/liveops/agent-maintenance.js"></script></head>`), 1), nil
}
