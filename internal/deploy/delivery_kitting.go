package deploy

import (
	"context"
	"database/sql"
	"net/http"
)

// DeliveryKitting uses the same application-scoped catalog and importer as the application model UI.
type DeliveryKitting struct {
	DB      *sql.DB
	Sources StorageSources
	Audit   func(*http.Request, string, string)
}

type DeliveryKitItem struct {
	ID      string
	Name    string
	Version string
	Type    string
	Updated any
}

func (k DeliveryKitting) service() service {
	return service{db: k.DB, store: k.Sources.Objects, credentialKey: k.Sources.CredentialKey, kittingBucket: k.Sources.KittingBucket, kittingKitRoot: k.Sources.KittingKitRoot, audit: k.Audit, authorizeLibraryModel: k.Sources.AuthorizeLibraryModel}
}

func (k DeliveryKitting) List(ctx context.Context, app, version, mode string) ([]DeliveryKitItem, error) {
	catalog, err := k.service().readKitting(ctx, app, version, mode)
	if err != nil {
		return nil, err
	}
	return deliveryKitItems(catalog.summary(app, nil, nil), app), nil
}

func (k DeliveryKitting) Import(ctx context.Context, app, actor, version, mode, id, kind string) (DeliveryKitItem, error) {
	var item DeliveryKitItem
	if !validObjectJSONName(id+".json") || kind != "model" && kind != "groupModel" {
		return item, modelError("所选应用模板或运行组无效")
	}
	models, groups := map[string]bool{}, map[string]bool{}
	if kind == "model" {
		models[id] = true
	} else {
		groups[id] = true
	}
	summary, err := k.service().importSelectedKitting(ctx, app, actor, version, mode, models, groups)
	if err != nil {
		return item, err
	}
	items := deliveryKitItems(summary, app)
	if len(items) != 1 || items[0].ID != id {
		return item, modelError("应用部署模板没有唯一的导入回执")
	}
	return items[0], nil
}

func deliveryKitItems(summary document, app string) []DeliveryKitItem {
	rows, _ := summary[app].([]document)
	out := make([]DeliveryKitItem, 0, len(rows))
	for _, row := range rows {
		item := DeliveryKitItem{ID: row.string("id"), Type: row.string("type"), Name: row.string("amName"), Version: row.string("amVersion"), Updated: row["updateDate"]}
		if item.Type == "groupModel" {
			item.Name = row.string("groupName")
			item.Version = row.string("groupVersion")
		}
		out = append(out, item)
	}
	return out
}
