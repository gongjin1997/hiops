package webui

import (
	"bytes"
	"errors"
)

type observationHandler struct {
	start       string
	next        string
	replacement string
}

// These boundaries identify the existing toolbar callbacks in the three
// shipped page chunks. Their network clients and selection state stay local
// to the compiled page; result feedback is shared.
func directoryObservationHandlers(role string, data []byte) ([]byte, error) {
	var handlers []observationHandler
	switch role {
	case "agent":
		handlers = []observationHandler{
			{`,ee=function(){F(!0),Object(wt["i"])({agentIds:I})`, `,te=function(){U(!0)}`,
				`,ee=function(){return window.LiveOpsObserveDirectory("agent/scan",function(){return Object(wt["i"])({agentIds:I})},Y,function(){R([])},F,f["default"])}`},
			{`,re=function(){Object(wt["g"])().then(`, `,ae=function(e){H({isInstall:`,
				`,re=function(){return window.LiveOpsObserveDirectory("agent/refresh",function(){return Object(wt["g"])()},function(){e.current()},null,null,f["default"])}`},
		}
	case "master":
		handlers = []observationHandler{
			{`,le=function(){q(!0),Object(E["f"])({masterIds:A})`, `,ue=function(e){B(!0),R(e)}`,
				`,le=function(){return window.LiveOpsObserveDirectory("master/scan",function(){return Object(E["f"])({masterIds:A})},re,function(){L([])},q,s["default"])}`},
		}
	case "router":
		handlers = []observationHandler{
			{`,ae=function(){B(!0),Object(j["i"])({routerIds:X})`, `,oe=function(e){R(!0),L(e)}`,
				`,ae=function(){return window.LiveOpsObserveDirectory("router/scan",function(){return Object(j["i"])({routerIds:X})},$,function(){H([])},B,s["default"])}`},
			{`,ce=function(){Object(j["g"])().then(`, `,le=function(e){v["a"].push("/nodemanage/router/`,
				`,ce=function(){return window.LiveOpsObserveDirectory("router/refresh",function(){return Object(j["g"])()},ee,null,null,s["default"])}`},
		}
	default:
		return nil, errors.New("节点目录类型无效")
	}
	for _, h := range handlers {
		if bytes.Count(data, []byte(h.start)) != 1 {
			return nil, errors.New("节点扫描或同步按钮不匹配")
		}
		start := bytes.Index(data, []byte(h.start))
		suffix := bytes.Index(data[start:], []byte(h.next))
		if suffix < len(h.start) || suffix > 1024 {
			return nil, errors.New("节点目录操作结束位置不匹配")
		}
		data = bytes.Replace(data, data[start:start+suffix], []byte(h.replacement), 1)
	}
	return data, nil
}
