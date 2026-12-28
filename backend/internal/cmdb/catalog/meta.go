package catalog

import (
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
