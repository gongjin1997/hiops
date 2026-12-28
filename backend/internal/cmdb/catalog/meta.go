package catalog

import (
	"strings"
	"time"

	"hiops/internal/envapi"
)

// Meta 是每条资产定义都有的归属和更新信息。
type Meta struct {
	ID        string `json:"id" label:"记录编号"`
	AppID     string `json:"appid" label:"所属应用编号"`
	UpdatedBy string `json:"updatedBy" label:"更新人编号"`
	UpdatedAt string `json:"updatedAt" label:"更新时间"`
}

// NewMeta 是写进一条资产定义的归属和更新信息。
func NewMeta(scope envapi.Scope, id string) Meta {
	return Meta{ID: id, AppID: scope.App, UpdatedBy: scope.Actor.ID, UpdatedAt: time.Now().UTC().Format(time.RFC3339)}
}

// Owned 是“这条记录没有写明属于别的应用或环境”的条件。归属有五种旧写法，任何一种
// 写了别人的，都不能改。旧记录可能一个都没写，留在自己的库里，允许改。
// payload 是列表达式，app、env 是占位符，比如 "$2"。
func Owned(payload, app, env string) string {
	agree := func(key, value string) string {
		return "COALESCE(" + payload + "->'" + key + `','null') IN ('null','""',to_jsonb(` + value + `::text))`
	}
	return strings.Join([]string{
		agree("appid", app), agree("appId", app),
		agree("envId", env), agree("environmentId", env), agree("projectId", env),
	}, " AND ")
}

// Visible 是“当前应用看得到这条记录”的条件：自己的、没写归属的。
func Visible(payload, app string) string {
	return "COALESCE(NULLIF(" + payload + "->>'appid',''),NULLIF(" + payload + "->>'appId',''),'') IN (''," + app + ")"
}

// FirstText 按顺序取第一个非空的字符串字段，用来兼容旧字段名。
func FirstText(doc map[string]any, keys ...string) string {
	for _, key := range keys {
		if text, _ := doc[key].(string); strings.TrimSpace(text) != "" {
			return strings.TrimSpace(text)
		}
	}
	return ""
}
