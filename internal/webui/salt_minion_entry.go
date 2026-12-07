package webui

import (
	"bytes"
	"errors"
)

func saltMinionEntry(data []byte) ([]byte, error) {
	anchor := []byte(`d.a.createElement(c["a"],{type:"primary",onClick:function(){return B()}},"\u65b0\u589e"),`)
	if bytes.Count(data, anchor) != 1 {
		return nil, errors.New("Salt 主控工具栏入口不匹配")
	}
	link := []byte(`d.a.createElement("a",{className:"ant-btn",href:"/liveops/systemcfg/"+location.search+"#/systemcfg/saltMinions"},"Minion 归属"),`)
	return bytes.Replace(data, anchor, append(anchor, link...), 1), nil
}
