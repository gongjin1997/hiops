package legacyappmodel

import (
	"database/sql"
	"net/http"
	"strings"
)

func (s service) queryFlavorTypes(r *http.Request, in document) (reply, error) {
	return s.queryCatalogFlavors(r, in, false)
}

func (s service) queryFlavors(r *http.Request, in document) (reply, error) {
	return s.queryCatalogFlavors(r, in, true)
}

func (s service) queryCatalogFlavors(r *http.Request, in document, wantFlavors bool) (reply, error) {
	biz, region, zone := in.string("bizTypeCode"), in.string("regionCode"), in.string("azCode")
	kind := in.string("flavorTypeCode")
	cloudApp := fieldAlias(in, "appId", "appid")
	project := fieldAlias(in, "projectId", "project")
	account := in.string("account")
	for _, value := range []string{biz, region, zone, kind, account, cloudApp, project} {
		if len(value) > 255 {
			return reply{}, modelError("规格查询条件过长")
		}
	}
	out := []document{}
	// The original editor asks for choices before all selectors have values.
	// Return a real empty selection until it identifies a cloud location.
	if strings.TrimSpace(biz) == "" || strings.TrimSpace(region) == "" || strings.TrimSpace(zone) == "" || wantFlavors && strings.TrimSpace(kind) == "" {
		return reply{Code: "200", Data: out}, nil
	}
	catalogKind := "flavorTypes"
	if wantFlavors {
		catalogKind = "flavors"
	}
	if s.cloudCatalogEnabled(catalogKind) {
		return s.queryCloudCatalog(r, in, catalogKind)
	}
	ctx, app := r.Context(), appID(r)
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	const selectCatalog = `
WITH catalog AS (
 SELECT payload, seq FROM liveops_deployment_doc
 WHERE family='dp_ec2template' AND payload->>'createdAppid'=$1
 AND coalesce(nullif(payload->>'bizType',''),payload->>'bizTypeCode')=$2
 AND coalesce(nullif(payload->>'region',''),payload->>'regionCode')=$3
 AND coalesce(nullif(payload->>'availabilityZone',''),payload->>'azCode')=$4
 AND ($5='' OR coalesce(nullif(payload->>'appid',''),payload->>'appId')=$5)
 AND ($6='' OR payload->>'account'=$6)
 AND ($9='' OR payload->>'projectId'=$9)
)
SELECT payload FROM catalog WHERE
 CASE WHEN $7::boolean THEN payload->>'flavorType'=$8 AND nullif(payload->>'flavor','') IS NOT NULL
 ELSE nullif(payload->>'flavorType','') IS NOT NULL END
ORDER BY seq DESC
LIMIT 10000`
	rows, err := tx.QueryContext(ctx, selectCatalog, app, biz, region, zone, cloudApp, account, wantFlavors, kind, project)
	if err != nil {
		return reply{}, err
	}
	defer rows.Close()
	seen := map[string]bool{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return reply{}, err
		}
		model, err := decodeDocument(raw)
		if err != nil {
			return reply{}, err
		}
		typeCode := model.string("flavorType")
		code, name := typeCode, model.string("flavorTypeName")
		if wantFlavors {
			code, name = model.string("flavor"), model.string("flavorName")
		}
		if seen[code] {
			continue
		}
		seen[code] = true
		if name == "" {
			name = code
		}
		value := document{
			"id": code, "code": code, "name": name, "value": code, "label": name,
			"flavorTypeCode": typeCode, "flavor_type_code": typeCode, "flavorType": typeCode,
		}
		if wantFlavors {
			value["flavorCode"], value["flavor_code"], value["flavorName"], value["flavor"] = code, code, name, code
			for _, key := range []string{"vcpus", "ram", "cpu", "memory"} {
				if v, exists := model[key]; exists {
					value[key] = v
				}
			}
		} else {
			value["flavorTypeName"], value["flavor_type_name"] = name, name
		}
		out = append(out, value)
	}
	if err := rows.Err(); err != nil {
		return reply{}, err
	}
	if err := rows.Close(); err != nil {
		return reply{}, err
	}
	return reply{Code: "200", Data: out}, tx.Commit()
}
