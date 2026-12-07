package legacyappmodel

import (
	"database/sql"
	"net/http"
)

func (s service) queryResourceImages(r *http.Request, in document) (reply, error) {
	region := fieldAlias(in, "region", "regionCode")
	zone := fieldAlias(in, "az", "azCode")
	if zone == "" {
		zone = in.string("availabilityZone")
	}
	cloudApp := fieldAlias(in, "appid", "appId")
	account := fieldAlias(in, "account", "accountId")
	project := fieldAlias(in, "projectId", "project")
	kind := fieldAlias(in, "bizType", "bizTypeCode")
	name := fieldAlias(in, "imageName", "name")
	securityArea := fieldAlias(in, "securityArea", "securityAreaCode")
	imageType := fieldAlias(in, "type", "imageType")
	flavorType := fieldAlias(in, "flavorType", "flavorTypeCode")
	for _, field := range []string{region, zone, cloudApp, account, project, kind, name, securityArea, imageType, flavorType} {
		if len(field) > 255 {
			return reply{}, modelError("镜像查询条件过长")
		}
	}
	app := appID(r)
	if app == "" {
		return reply{}, modelError("当前应用标识不能为空")
	}
	if s.cloudCatalogEnabled("images") && cloudApp != "" && account != "" {
		return s.queryCloudCatalog(r, in, "images")
	}
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `
SELECT DISTINCT ON (payload->>'imageId') payload
FROM liveops_deployment_doc
WHERE family='dp_ec2template' AND payload->>'createdAppid'=$1 AND nullif(payload->>'imageId','') IS NOT NULL
 AND ($2='' OR coalesce(nullif(payload->>'region',''),payload->>'regionCode')=$2)
 AND ($3='' OR coalesce(nullif(payload->>'availabilityZone',''),payload->>'azCode')=$3)
 AND ($4='' OR coalesce(nullif(payload->>'appid',''),payload->>'appId')=$4)
 AND ($5='' OR payload->>'account'=$5)
 AND ($6='' OR payload->>'projectId'=$6)
 AND ($7='' OR coalesce(nullif(payload->>'bizType',''),payload->>'bizTypeCode')=$7)
 AND ($8='' OR strpos(coalesce(nullif(payload->>'imageName',''),payload->>'imageId'),$8)>0)
 AND ($9='' OR coalesce(nullif(payload->>'securityArea',''),payload->>'securityAreaCode')=$9)
 AND ($10='' OR coalesce(nullif(payload->>'imageType',''),payload->>'type')=$10)
 AND ($11='' OR coalesce(nullif(payload->>'flavorType',''),payload->>'flavorTypeCode')=$11)
ORDER BY payload->>'imageId',seq DESC LIMIT 1000`, app, region, zone, cloudApp, account, project, kind, name, securityArea, imageType, flavorType)
	if err != nil {
		return reply{}, err
	}
	defer rows.Close()
	out := []document{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return reply{}, err
		}
		source, err := decodeDocument(raw)
		if err != nil {
			return reply{}, err
		}
		id, label := source.string("imageId"), source.string("imageName")
		if label == "" {
			label = id
		}
		item := document{"id": id, "name": label, "imageId": id, "imageName": label, "image_id": id, "image_name": label}
		if volumes := source["imageVolumes"]; volumes != nil {
			item["imageVolumes"], item["volumes"] = volumes, volumes
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return reply{}, err
	}
	if err := rows.Close(); err != nil {
		return reply{}, err
	}
	return reply{Code: "200", Data: out}, tx.Commit()
}
