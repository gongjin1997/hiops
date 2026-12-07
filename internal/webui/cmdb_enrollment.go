package webui

import (
	"bytes"
	"errors"
)

func cmdbEnrollmentEntry(data []byte) ([]byte, error) {
	// Add a normal link to the archived /hosts toolbar beside its scan action.
	// Other tables share this component but keep their own actions.
	anchor := []byte(`u.a.createElement(v["a"],{onClick:J},"\u626b\u63cfagent\u72b6\u6001"),`)
	if bytes.Count(data, anchor) != 1 {
		return nil, errors.New("CMDB 主机工具栏入口不匹配")
	}
	link := []byte(`"/hosts"===M&&u.a.createElement("a",{className:"ant-btn",title:r.length>1?"请选择一台主机":void 0,"aria-disabled":r.length>1?true:void 0,href:r.length>1?void 0:"/liveops/systemcfg/?"+(function(){var p=new URLSearchParams(location.search),e=p.get("viewEnvironment"),q=new URLSearchParams({hostEnrollment:"1"}),a=r[0];if(e)q.set("viewEnvironment",e);if(a){q.set("cmdbHost",a.host_name||"");q.set("cmdbAddress",a.host_innerip||"")}return q.toString()})()+"#/systemcfg/hostSoftware"},"接入已有主机"),`)
	data = bytes.Replace(data, anchor, append(anchor, link...), 1)

	// The main host table uses configured properties. Supply readable identity
	// and state columns on fresh scopes without any column definitions.
	columns := []byte(`J=G.currentColumn.map(function(e,t){var n={title:e.propertyName,dataIndex:e.propertyId`)
	hostColumns := []byte(`J=(function(){var cs=G.currentColumn;if("/hosts"!==e.location.pathname)return cs;if(!cs.length)cs=[{propertyId:"host_name",propertyName:"主机名称"},{propertyId:"host_innerip",propertyName:"主机 IP"}];return G.allColumns.some(function(c){return c.propertyId==="agent_status"})?cs:cs.concat({propertyId:"agent_status",propertyName:"Agent 状态"})})().map(function(e,t){var n={title:e.propertyName,dataIndex:e.propertyId`)
	status := []byte(`Q=function(e,t){return"true"===e[t]?u.a.createElement(p["a"],{color:"green"},"\u6b63\u5e38"):u.a.createElement(p["a"],{color:"red"},"\u5f02\u5e38")}`)
	hostStatus := []byte(`Q=function(e,t){var s=e[t];if("agent_status"===t){var a=e.ap_agent_equipment&&e.ap_agent_equipment[0];if(a&&typeof a.run_state==="boolean")s=a.run_state?"true":"false";if(s!=="true"&&s!=="false"&&typeof s!=="boolean")return u.a.createElement(p["a"],null,"未安装");if(s===true)s="true"}return"true"===s?u.a.createElement(p["a"],{color:"green"},"\u6b63\u5e38"):u.a.createElement(p["a"],{color:"red"},"\u5f02\u5e38")}`)
	if bytes.Count(data, columns) != 1 || bytes.Count(data, status) != 1 {
		return nil, errors.New("CMDB 主机状态列不匹配")
	}
	data = bytes.Replace(data, columns, hostColumns, 1)
	return bytes.Replace(data, status, hostStatus, 1), nil
}
