package model

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"hiops/internal/deploy/contract"

	"github.com/lib/pq"
)

func (s Service) RegisterVersionedModels(m *http.ServeMux, access func(http.Handler) http.Handler) {
	m.Handle("POST "+contract.VersionedModelPrefix+"/query", access(s.Handle(s.queryVersionedModels)))
	m.Handle("POST "+contract.VersionedModelPrefix+"/delete", access(s.Handle(s.deleteVersionedModel)))
	m.Handle("POST "+contract.AppModelVersionPrefix+"/save", access(s.Handle(s.saveAppModelVersion)))
	m.Handle("POST "+contract.AppModelVersionPrefix+"/delete", access(s.Handle(s.deleteAppModelVersion)))
	m.Handle("POST "+contract.AppModelVersionPrefix+"/queryVersion", access(s.Handle(s.queryAppModelVersion)))

	m.Handle("POST "+contract.VersionedGroupPrefix+"/query", access(s.Handle(s.queryVersionedGroups)))
	m.Handle("POST "+contract.VersionedGroupPrefix+"/delete", access(s.Handle(s.deleteVersionedGroup)))
	m.Handle("POST "+contract.AppModelGroupVersionPref+"/save", access(s.Handle(s.saveAppModelGroupVersion)))
	m.Handle("POST "+contract.AppModelGroupVersionPref+"/delete", access(s.Handle(s.deleteAppModelGroupVersion)))
	m.Handle("POST "+contract.AppModelGroupVersionPref+"/queryVersion", access(s.Handle(s.queryAppModelGroupVersion)))
}

func loadFamilyDocsForApp(ctx context.Context, tx *sql.Tx, family, app string) ([]contract.Document, error) {
	table, hasFamily := contract.TableForFamily(family)
	var rows *sql.Rows
	var err error
	if hasFamily {
		rows, err = tx.QueryContext(ctx,
			`SELECT payload FROM `+table+` WHERE family=$1 AND payload->>'appId'=$2 ORDER BY seq DESC`,
			family, app)
	} else {
		rows, err = tx.QueryContext(ctx,
			`SELECT payload FROM `+table+` WHERE payload->>'appId'=$1 ORDER BY seq DESC`,
			app)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []contract.Document{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var d contract.Document
		if err := json.Unmarshal(raw, &d); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func strictStringVarField(m map[string]any, prefix string, candidates ...string) (val, field string, ok bool) {
	defaultField := prefix + "." + candidates[0]
	var (
		foundEmpty bool
		emptyField string
	)
	for _, cand := range candidates {
		raw, exists := m[cand]
		if !exists || raw == nil {
			continue
		}
		fieldPath := prefix + "." + cand
		s, isStr := raw.(string)
		if !isStr {
			return "", fieldPath, false
		}
		if strings.TrimSpace(s) != "" {
			return s, fieldPath, true
		}
		if !foundEmpty {
			foundEmpty, emptyField = true, fieldPath
		}
	}
	if foundEmpty {
		return "", emptyField, true
	}
	return "", defaultField, true
}

func validateDeclaredVars(raw any) ([]contract.Document, error) {
	if raw == nil {
		return nil, nil
	}
	arr, ok := raw.([]any)
	if !ok {
		return nil, contract.ModelError("declaredVars 须为数组")
	}
	out := make([]contract.Document, 0, len(arr))
	seen := make(map[string]bool, len(arr))
	for i, entry := range arr {
		prefix := fmt.Sprintf("declaredVars[%d]", i)
		m, ok := entry.(map[string]any)
		if !ok {
			return nil, contract.ModelError(fmt.Sprintf("%s: 元素格式无效", prefix))
		}
		rawKey, keyField, keyOK := strictStringVarField(m, prefix, "key", "varName")
		if !keyOK {
			return nil, contract.ModelError(fmt.Sprintf("%s: 变量名须为字符串", keyField))
		}
		k := strings.TrimSpace(rawKey)
		if k == "" {
			return nil, contract.ModelError(fmt.Sprintf("%s: 变量名不能为空", keyField))
		}
		if utf8.RuneCountInString(k) > 64 {
			return nil, contract.ModelError(fmt.Sprintf("%s: 变量名长度不能超过64", keyField))
		}
		if seen[k] {
			return nil, contract.ModelError(fmt.Sprintf("%s: 变量名 %q 重复", keyField, k))
		}
		seen[k] = true

		rawType, typeField, typeOK := strictStringVarField(m, prefix, "varType", "type")
		if !typeOK {
			return nil, contract.ModelError(fmt.Sprintf("%s: 变量类型须为字符串，仅支持 string、hosts 或 boolean", typeField))
		}
		rawType = strings.TrimSpace(rawType)
		varType, validType := contract.NormalizeLegacyParamType(rawType)
		if !validType {
			return nil, contract.ModelError(fmt.Sprintf("%s: 不支持的变量类型 %q，仅支持 string、hosts 或 boolean", typeField, rawType))
		}
		rawDesc, descField, descOK := strictStringVarField(m, prefix, "desc", "description")
		if !descOK {
			return nil, contract.ModelError(fmt.Sprintf("%s: 变量说明须为字符串", descField))
		}
		desc := strings.TrimSpace(rawDesc)
		if utf8.RuneCountInString(desc) > 2000 {
			return nil, contract.ModelError(fmt.Sprintf("%s: 变量说明长度不能超过2000", descField))
		}

		var (
			rawDefault any
			defField   = prefix + ".defaultVal"
			hasDefault bool
		)
		if v, exists := m["defaultVal"]; exists {
			rawDefault, defField, hasDefault = v, prefix+".defaultVal", true
		} else if v, exists := m["defaultValue"]; exists {
			rawDefault, defField, hasDefault = v, prefix+".defaultValue", true
		}

		item := contract.Document{"key": k, "varType": varType}
		if desc != "" {
			item["desc"] = desc
		}
		switch varType {
		case contract.ParamTypeBoolean:
			if hasDefault {
				boolVal, provided, validBool := contract.ParseStrictBoolValue(rawDefault)
				if !validBool {
					return nil, contract.ModelError(fmt.Sprintf("%s: 布尔变量默认值仅支持 true 或 false", defField))
				}
				if provided {
					item["defaultVal"] = boolVal
				}
			}
		case contract.ParamTypeHosts:
			if hasDefault && rawDefault != nil {
				formatted, provided, validHosts := contract.FormatHostParamValue(rawDefault)
				if !validHosts {
					return nil, contract.ModelError(fmt.Sprintf("%s: 主机变量默认值须为主机名字符串或主机列表", defField))
				}
				if provided {
					item["defaultVal"] = formatted
				}
			}
		default:
			if hasDefault && rawDefault != nil {
				strVal, isStr := rawDefault.(string)
				if !isStr {
					return nil, contract.ModelError(fmt.Sprintf("%s: 文本变量默认值须为字符串", defField))
				}
				if utf8.RuneCountInString(strVal) > 2000 {
					return nil, contract.ModelError(fmt.Sprintf("%s: 变量值长度不能超过2000", defField))
				}
				if strVal != "" {
					item["defaultVal"] = strVal
				}
			}
		}
		out = append(out, item)
	}
	return out, nil
}

func (s Service) queryVersionedModels(r *http.Request, in contract.Document) (contract.Reply, error) {
	app := contract.AppID(r)
	tx, err := s.DB.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()

	all, err := loadFamilyDocsForApp(r.Context(), tx, contract.VersionedModelFamily, app)
	if err != nil {
		return contract.Reply{}, err
	}
	seen := make(map[string]bool, len(all))
	for _, d := range all {
		seen[d.String("amId")] = true
	}
	if legacyModels, lerr := loadFamilyDocsForApp(r.Context(), tx, contract.ModelFamily, app); lerr == nil {
		for _, m := range legacyModels {
			if id := m.String("amId"); id != "" && !seen[id] {
				all = append(all, legacyModelAsVersionedParent(m))
				seen[id] = true
			}
		}
	}
	idFilter := strings.TrimSpace(in.String("amId"))
	nameFilter := strings.ToLower(strings.TrimSpace(in.String("amName")))
	typeFilter := strings.TrimSpace(in.String("amType"))

	filtered := make([]contract.Document, 0, len(all))
	for _, d := range all {
		if idFilter != "" && d.String("amId") != idFilter {
			continue
		}
		if nameFilter != "" && !strings.Contains(strings.ToLower(d.String("amName")), nameFilter) {
			continue
		}
		if typeFilter != "" && d.String("amType") != typeFilter {
			continue
		}
		filtered = append(filtered, d)
	}
	sort.SliceStable(filtered, func(i, j int) bool {
		return filtered[i].String("lasteUpadteDate") > filtered[j].String("lasteUpadteDate")
	})
	total := len(filtered)
	pageNum, pageSize := positiveInt(in["pageNum"], 1), positiveInt(in["pageSize"], 20)
	if pageSize > 500 {
		pageSize = 500
	}
	start := (pageNum - 1) * pageSize
	if start > total {
		start = total
	}
	end := start + pageSize
	if end > total {
		end = total
	}
	for _, d := range filtered[start:end] {
		delete(d, "v1Revisions")
		delete(d, "v1Managed")
		for _, v := range d.Objects("versions") {
			AnnotateRetiredSteps(v.Objects("steps"))
		}
	}
	return contract.Reply{Code: "200", Total: &total, Data: filtered[start:end]}, nil
}

func (s Service) deleteVersionedModel(r *http.Request, in contract.Document) (contract.Reply, error) {
	amID := strings.TrimSpace(in.String("amId"))
	if amID == "" {
		return contract.Reply{}, contract.ModelError("模板ID不能为空")
	}
	app := contract.AppID(r)
	tx, err := s.LockWrites(r.Context())
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()
	if err := guardTemplateVersion(r.Context(), tx, app, "", true, amID); err != nil {
		return contract.Reply{}, err
	}

	doc, err := contract.FindDocument(r.Context(), tx, contract.VersionedModelFamily, amID, "amId", app, false)
	if errors.Is(err, sql.ErrNoRows) || doc == nil {
		return contract.Reply{}, contract.ModelError("模板不存在或无权操作")
	}
	if err != nil {
		return contract.Reply{}, err
	}
	if err := checkVersionedModelReferences(r.Context(), tx, app, amID, ""); err != nil {
		return contract.Reply{}, err
	}
	if _, err := tx.ExecContext(r.Context(),
		`DELETE FROM deploy_template_versions WHERE id=$1`, amID); err != nil {
		return contract.Reply{}, err
	}
	// Remove bridged legacy document if present.
	_, _ = tx.ExecContext(r.Context(),
		`DELETE FROM deploy_templates WHERE family=$1 AND id=$2 AND payload->>'appId'=$3`, contract.ModelFamily, amID, app)

	if err := tx.Commit(); err != nil {
		return contract.Reply{}, err
	}
	s.Record(r, "appmodel.version.delete", amID)
	return contract.Reply{Code: "200", Data: amID}, nil
}

func (s Service) saveAppModelVersion(r *http.Request, in contract.Document) (contract.Reply, error) {
	app := contract.AppID(r)
	user := r.Header.Get("userid")
	now := time.Now().Format(contract.TimeFormat)

	amID := strings.TrimSpace(in.String("amId"))
	amName := strings.TrimSpace(in.String("amName"))
	amVersion := strings.TrimSpace(in.String("amVersion"))
	amType := strings.TrimSpace(in.String("amType"))
	if amType == "" {
		amType = "app"
	}
	if amName == "" && amID == "" {
		return contract.Reply{}, contract.ModelError("模板名称不能为空")
	}
	if utf8.RuneCountInString(amName) > 64 {
		return contract.Reply{}, contract.ModelError("模板名称长度不能超过64")
	}
	if amVersion == "" {
		return contract.Reply{}, contract.ModelError("版本号不能为空")
	}
	if utf8.RuneCountInString(amVersion) > 64 {
		return contract.Reply{}, contract.ModelError("版本号长度不能超过64")
	}
	steps := in.Objects("steps")
	if len(steps) == 0 {
		return contract.Reply{}, contract.ModelError("步骤列表不能为空")
	}
	for _, st := range steps {
		if err := ValidateStep(st); err != nil {
			return contract.Reply{}, err
		}
	}
	declaredVars, err := validateDeclaredVars(in["declaredVars"])
	if err != nil {
		return contract.Reply{}, err
	}

	tx, err := s.LockWrites(r.Context())
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()
	if err := guardTemplateVersion(r.Context(), tx, app, amVersion, false, amID); err != nil {
		return contract.Reply{}, err
	}

	var parent contract.Document
	if amID == "" {
		existing, err := loadFamilyDocsForApp(r.Context(), tx, contract.VersionedModelFamily, app)
		if err != nil {
			return contract.Reply{}, err
		}
		for _, d := range existing {
			if d.String("amName") == amName {
				return contract.Reply{}, contract.ModelError("模板名称已存在")
			}
		}
		amID = contract.UUID()
		parent = contract.Document{
			"amId":            amID,
			"amName":          amName,
			"amType":          amType,
			"appId":           app,
			"appName":         r.Header.Get("appname"),
			"share":           contract.DefaultString(in.String("share"), "N"),
			"createBy":        user,
			"createDate":      now,
			"lastUpdateBy":    user,
			"lasteUpadteDate": now,
			"deployNum":       0,
			"versions":        []any{},
		}
	} else {
		parent, err = versionParentForWrite(r.Context(), tx, app, amID)
		if errors.Is(err, sql.ErrNoRows) {
			legacy, lerr := contract.FindDocument(r.Context(), tx, contract.ModelFamily, amID, "amId", app, false)
			if lerr == nil && legacy != nil {
				parent = legacyModelAsVersionedParent(legacy)
				err = nil
			}
		}
		if errors.Is(err, sql.ErrNoRows) || parent == nil {
			return contract.Reply{}, contract.ModelError("关联模板不存在")
		}
		if err != nil {
			return contract.Reply{}, err
		}
		if amName != "" {
			parent["amName"] = amName
		}
		if in.String("amType") != "" {
			parent["amType"] = amType
		}
		parent["lastUpdateBy"] = user
		parent["lasteUpadteDate"] = now
	}

	verDoc := contract.Document{
		"amId":            amID,
		"amName":          parent.String("amName"),
		"amVersion":       amVersion,
		"amType":          parent.String("amType"),
		"appId":           app,
		"descInfo":        in.String("descInfo"),
		"steps":           in["steps"],
		"stepParams":      in["stepParams"],
		"declaredVars":    declaredVars,
		"deployNum":       0,
		"createBy":        user,
		"createDate":      now,
		"lastUpdateBy":    user,
		"lasteUpadteDate": now,
	}

	versions := parent.Objects("versions")
	replaced := false
	for i, v := range versions {
		if v.String("amVersion") == amVersion {
			verDoc["deployNum"] = v["deployNum"]
			verDoc["createBy"] = v.String("createBy")
			verDoc["createDate"] = v.String("createDate")
			versions[i] = verDoc
			replaced = true
			break
		}
	}
	if !replaced {
		versions = append(versions, verDoc)
	}
	rawVersions := make([]any, len(versions))
	for i, v := range versions {
		rawVersions[i] = v
	}
	parent["versions"] = rawVersions
	parent["latestVersion"] = amVersion

	if err := contract.SaveDocument(r.Context(), tx, contract.VersionedModelFamily, amID, parent); err != nil {
		return contract.Reply{}, err
	}
	// Bridge into legacy dp_appmodel_t so deployApp can deploy this versioned model immediately.
	legacyDoc := contract.Document{
		"amId":            amID,
		"amName":          parent.String("amName"),
		"amVersion":       amVersion,
		"amType":          parent.String("amType"),
		"appId":           app,
		"share":           parent.String("share"),
		"descInfo":        in.String("descInfo"),
		"steps":           in["steps"],
		"stepParams":      in["stepParams"],
		"declaredVars":    declaredVars,
		"createBy":        verDoc.String("createBy"),
		"createDate":      verDoc.String("createDate"),
		"lastUpdateBy":    user,
		"lasteUpadteDate": now,
	}
	if err := contract.SaveDocument(r.Context(), tx, contract.ModelFamily, amID, legacyDoc); err != nil {
		return contract.Reply{}, err
	}

	if err := tx.Commit(); err != nil {
		return contract.Reply{}, err
	}
	s.Record(r, "appmodel.version.save", amID+":"+amVersion)
	return contract.Reply{Code: "200", Data: contract.Document{"amId": amID, "amVersion": amVersion}}, nil
}

func (s Service) deleteAppModelVersion(r *http.Request, in contract.Document) (contract.Reply, error) {
	amID := strings.TrimSpace(in.String("amId"))
	amVersion := strings.TrimSpace(in.String("amVersion"))
	if amID == "" || amVersion == "" {
		return contract.Reply{}, contract.ModelError("模板ID和版本号不能为空")
	}
	app := contract.AppID(r)
	tx, err := s.LockWrites(r.Context())
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()
	if err := guardTemplateVersion(r.Context(), tx, app, amVersion, true, amID); err != nil {
		return contract.Reply{}, err
	}

	parent, err := versionParentForWrite(r.Context(), tx, app, amID)
	if errors.Is(err, sql.ErrNoRows) || parent == nil {
		return contract.Reply{}, contract.ModelError("关联模板不存在")
	}
	if err != nil {
		return contract.Reply{}, err
	}
	if err := checkVersionedModelReferences(r.Context(), tx, app, amID, amVersion); err != nil {
		return contract.Reply{}, err
	}
	versions := parent.Objects("versions")
	kept := make([]any, 0, len(versions))
	found := false
	for _, v := range versions {
		if v.String("amVersion") == amVersion {
			found = true
			continue
		}
		kept = append(kept, v)
	}
	if !found {
		return contract.Reply{}, contract.ModelError("模板版本不存在")
	}
	parent["versions"] = kept
	parent["lastUpdateBy"] = r.Header.Get("userid")
	parent["lasteUpadteDate"] = time.Now().Format(contract.TimeFormat)
	if err := contract.SaveDocument(r.Context(), tx, contract.VersionedModelFamily, amID, parent); err != nil {
		return contract.Reply{}, err
	}
	if err := tx.Commit(); err != nil {
		return contract.Reply{}, err
	}
	s.Record(r, "appmodel.version.deleteVersion", amID+":"+amVersion)
	return contract.Reply{Code: "200", Data: contract.Document{"amId": amID, "amVersion": amVersion}}, nil
}

func (s Service) queryAppModelVersion(r *http.Request, in contract.Document) (contract.Reply, error) {
	amID := strings.TrimSpace(in.String("amId"))
	amVersion := strings.TrimSpace(in.String("amVersion"))
	if amID == "" {
		return contract.Reply{}, contract.ModelError("模板ID不能为空")
	}
	app := contract.AppID(r)
	tx, err := s.DB.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()

	parent, err := contract.FindDocument(r.Context(), tx, contract.VersionedModelFamily, amID, "amId", app, false)
	if errors.Is(err, sql.ErrNoRows) || parent == nil {
		if legacy, lerr := contract.FindDocument(r.Context(), tx, contract.ModelFamily, amID, "amId", app, true); lerr == nil && legacy != nil {
			parent = legacyModelAsVersionedParent(legacy)
			err = nil
		}
	}
	if errors.Is(err, sql.ErrNoRows) || parent == nil {
		return contract.Reply{}, contract.ModelError("关联模板不存在")
	}
	if err != nil {
		return contract.Reply{}, err
	}
	versions := parent.Objects("versions")
	for _, v := range versions {
		AnnotateRetiredSteps(v.Objects("steps"))
	}
	if amVersion != "" {
		for _, v := range versions {
			if v.String("amVersion") == amVersion {
				return contract.Reply{Code: "200", Data: v}, nil
			}
		}
		return contract.Reply{}, contract.ModelError("模板版本不存在")
	}
	total := len(versions)
	return contract.Reply{Code: "200", Total: &total, Data: versions}, nil
}

func (s Service) queryVersionedGroups(r *http.Request, in contract.Document) (contract.Reply, error) {
	app := contract.AppID(r)
	tx, err := s.DB.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()

	all, err := loadFamilyDocsForApp(r.Context(), tx, contract.VersionedModelGroupFamily, app)
	if err != nil {
		return contract.Reply{}, err
	}
	seenGroups := make(map[string]bool, len(all))
	for _, d := range all {
		seenGroups[contract.FirstNonEmpty(d.String("groupId"), d.String("id"))] = true
	}
	if legacyGroups, lerr := loadFamilyDocsForApp(r.Context(), tx, contract.ModelGroupFamily, app); lerr == nil {
		for _, g := range legacyGroups {
			if gid := contract.FirstNonEmpty(g.String("id"), g.String("groupId")); gid != "" && !seenGroups[gid] {
				all = append(all, legacyGroupAsVersionedParent(g))
				seenGroups[gid] = true
			}
		}
	}
	idFilter := strings.TrimSpace(in.String("groupId"))
	if idFilter == "" {
		idFilter = strings.TrimSpace(in.String("id"))
	}
	nameFilter := strings.ToLower(strings.TrimSpace(in.String("groupName")))
	filtered := make([]contract.Document, 0, len(all))
	for _, d := range all {
		if idFilter != "" && d.String("groupId") != idFilter && d.String("id") != idFilter {
			continue
		}
		if nameFilter != "" && !strings.Contains(strings.ToLower(d.String("groupName")), nameFilter) {
			continue
		}
		filtered = append(filtered, d)
	}
	sort.SliceStable(filtered, func(i, j int) bool {
		return filtered[i].String("lasteUpadteDate") > filtered[j].String("lasteUpadteDate")
	})
	total := len(filtered)
	pageNum, pageSize := positiveInt(in["pageNum"], 1), positiveInt(in["pageSize"], 20)
	if pageSize > 500 {
		pageSize = 500
	}
	start := (pageNum - 1) * pageSize
	if start > total {
		start = total
	}
	end := start + pageSize
	if end > total {
		end = total
	}
	for _, d := range filtered[start:end] {
		for _, v := range d.Objects("versions") {
			AnnotateRetiredSteps(v.Objects("steps"))
		}
	}
	return contract.Reply{Code: "200", Total: &total, Data: filtered[start:end]}, nil
}

func (s Service) deleteVersionedGroup(r *http.Request, in contract.Document) (contract.Reply, error) {
	groupID := strings.TrimSpace(in.String("groupId"))
	if groupID == "" {
		groupID = strings.TrimSpace(in.String("id"))
	}
	if groupID == "" {
		return contract.Reply{}, contract.ModelError("运行组ID不能为空")
	}
	app := contract.AppID(r)
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()

	doc, err := contract.FindDocument(r.Context(), tx, contract.VersionedModelGroupFamily, groupID, "groupId", app, false)
	if errors.Is(err, sql.ErrNoRows) || doc == nil {
		return contract.Reply{}, contract.ModelError("关联运行组不存在")
	}
	if err != nil {
		return contract.Reply{}, err
	}
	if _, err := tx.ExecContext(r.Context(),
		`DELETE FROM deploy_run_group_versions WHERE id=$1`, groupID); err != nil {
		return contract.Reply{}, err
	}
	_, _ = tx.ExecContext(r.Context(),
		`DELETE FROM deploy_run_groups WHERE family=$1 AND id=$2 AND payload->>'appId'=$3`, contract.ModelGroupFamily, groupID, app)

	if err := tx.Commit(); err != nil {
		return contract.Reply{}, err
	}
	s.Record(r, "appmodelgroup.version.delete", groupID)
	return contract.Reply{Code: "200", Data: groupID}, nil
}

func (s Service) resolveVersionedMemberModel(ctx context.Context, tx *sql.Tx, app, amID, amVersion string) (contract.Document, error) {
	if parent, err := contract.FindDocument(ctx, tx, contract.VersionedModelFamily, amID, "amId", app, false); err == nil && parent != nil {
		for _, v := range parent.Objects("versions") {
			if amVersion == "" || v.String("amVersion") == amVersion {
				return v, nil
			}
		}
	}
	if legacy, err := contract.FindDocument(ctx, tx, contract.ModelFamily, amID, "amId", app, true); err == nil && legacy != nil {
		if amVersion == "" || legacy.String("amVersion") == amVersion {
			return legacy, nil
		}
	}
	return nil, sql.ErrNoRows
}

func (s Service) saveAppModelGroupVersion(r *http.Request, in contract.Document) (contract.Reply, error) {
	app := contract.AppID(r)
	user := r.Header.Get("userid")
	now := time.Now().Format(contract.TimeFormat)

	groupID := strings.TrimSpace(in.String("groupId"))
	groupName := strings.TrimSpace(in.String("groupName"))
	groupVersion := strings.TrimSpace(in.String("groupVersion"))
	if groupName == "" {
		return contract.Reply{}, contract.ModelError("运行组名称不能为空")
	}
	if utf8.RuneCountInString(groupName) > 64 {
		return contract.Reply{}, contract.ModelError("运行组名称长度不能超过64")
	}
	if groupVersion == "" {
		return contract.Reply{}, contract.ModelError("版本号不能为空")
	}
	if utf8.RuneCountInString(groupVersion) > 64 {
		return contract.Reply{}, contract.ModelError("运行组版本长度不能超过64")
	}
	members := in.Objects("amMembers")
	if len(members) == 0 || len(members) > 100 {
		return contract.Reply{}, contract.ModelError("模板成员数量超过允许范围（1 - 100）")
	}
	if utf8.RuneCountInString(in.String("descInfo")) > 256 {
		return contract.Reply{}, contract.ModelError("描述文字长度不能超过256")
	}

	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()

	for _, member := range members {
		mID := strings.TrimSpace(member.String("amId"))
		mVer := strings.TrimSpace(member.String("amVersion"))
		if _, err := s.resolveVersionedMemberModel(r.Context(), tx, app, mID, mVer); err != nil {
			return contract.Reply{}, contract.ModelError(fmt.Sprintf("关联基础模板%s/%s/%s不存在", member.String("aliaName"), mID, mVer))
		}
	}

	var parent contract.Document
	if groupID == "" {
		existing, err := loadFamilyDocsForApp(r.Context(), tx, contract.VersionedModelGroupFamily, app)
		if err != nil {
			return contract.Reply{}, err
		}
		for _, g := range existing {
			if g.String("groupName") == groupName {
				return contract.Reply{}, contract.ModelError("运行组名称已存在")
			}
		}
		groupID = contract.UUID()
		parent = contract.Document{
			"id":              groupID,
			"groupId":         groupID,
			"groupName":       groupName,
			"appId":           app,
			"appName":         r.Header.Get("appname"),
			"serviceName":     in.String("serviceName"),
			"microService":    in.String("microService"),
			"createBy":        user,
			"createDate":      now,
			"lastUpdateBy":    user,
			"lasteUpadteDate": now,
			"deployNum":       0,
			"versions":        []any{},
		}
	} else {
		parent, err = contract.FindDocument(r.Context(), tx, contract.VersionedModelGroupFamily, groupID, "groupId", app, false)
		if errors.Is(err, sql.ErrNoRows) || parent == nil {
			if legacy, lerr := contract.FindDocument(r.Context(), tx, contract.ModelGroupFamily, groupID, "id", app, false); lerr == nil && legacy != nil {
				parent = legacyGroupAsVersionedParent(legacy)
				err = nil
			}
		}
		if errors.Is(err, sql.ErrNoRows) || parent == nil {
			return contract.Reply{}, contract.ModelError("关联运行组不存在")
		}
		if err != nil {
			return contract.Reply{}, err
		}
		parent["groupName"] = groupName
		parent["lastUpdateBy"] = user
		parent["lasteUpadteDate"] = now
	}

	verDoc := contract.Document{
		"groupId":          groupID,
		"groupName":        groupName,
		"groupVersion":     groupVersion,
		"amMembers":        in["amMembers"],
		"descInfo":         in.String("descInfo"),
		"packageFile":      in.String("packageFile"),
		"defaultFlageId":   in.String("defaultFlageId"),
		"defaultFlageName": in.String("defaultFlageName"),
		"stepParams":       in["stepParams"],
		"deployNum":        0,
		"createBy":         user,
		"createDate":       now,
		"lastUpdateBy":     user,
		"lasteUpadteDate":  now,
	}

	versions := parent.Objects("versions")
	replaced := false
	for i, v := range versions {
		if v.String("groupVersion") == groupVersion {
			verDoc["deployNum"] = v["deployNum"]
			verDoc["createBy"] = v.String("createBy")
			verDoc["createDate"] = v.String("createDate")
			versions[i] = verDoc
			replaced = true
			break
		}
	}
	if !replaced {
		versions = append(versions, verDoc)
	}
	rawVersions := make([]any, len(versions))
	for i, v := range versions {
		rawVersions[i] = v
	}
	parent["versions"] = rawVersions
	parent["latestVersion"] = groupVersion

	if err := contract.SaveDocument(r.Context(), tx, contract.VersionedModelGroupFamily, groupID, parent); err != nil {
		return contract.Reply{}, err
	}
	// Bridge into legacy dp_appmodelgroup_t for seamless appModelGroup/deploy execution.
	legacyGroup := contract.Document{
		"id":               groupID,
		"groupName":        groupName,
		"groupVersion":     groupVersion,
		"appId":            app,
		"serviceName":      parent.String("serviceName"),
		"microService":     parent.String("microService"),
		"amMembers":        in["amMembers"],
		"defaultFlageId":   in.String("defaultFlageId"),
		"defaultFlageName": in.String("defaultFlageName"),
		"descInfo":         in.String("descInfo"),
		"packageFile":      in.String("packageFile"),
		"createBy":         verDoc.String("createBy"),
		"createDate":       verDoc.String("createDate"),
		"lastUpdateBy":     user,
		"lasteUpadteDate":  now,
	}
	if err := contract.SaveDocument(r.Context(), tx, contract.ModelGroupFamily, groupID, legacyGroup); err != nil {
		return contract.Reply{}, err
	}

	if err := tx.Commit(); err != nil {
		return contract.Reply{}, err
	}
	s.Record(r, "appmodelgroup.version.save", groupID+":"+groupVersion)
	return contract.Reply{Code: "200", Data: contract.Document{"groupId": groupID, "groupVersion": groupVersion}}, nil
}

func (s Service) deleteAppModelGroupVersion(r *http.Request, in contract.Document) (contract.Reply, error) {
	groupID := strings.TrimSpace(in.String("groupId"))
	groupVersion := strings.TrimSpace(in.String("groupVersion"))
	if groupID == "" || groupVersion == "" {
		return contract.Reply{}, contract.ModelError("运行组ID和版本号不能为空")
	}
	app := contract.AppID(r)
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()

	parent, err := contract.FindDocument(r.Context(), tx, contract.VersionedModelGroupFamily, groupID, "groupId", app, false)
	if errors.Is(err, sql.ErrNoRows) || parent == nil {
		return contract.Reply{}, contract.ModelError("关联运行组不存在")
	}
	if err != nil {
		return contract.Reply{}, err
	}
	versions := parent.Objects("versions")
	kept := make([]any, 0, len(versions))
	found := false
	for _, v := range versions {
		if v.String("groupVersion") == groupVersion {
			found = true
			continue
		}
		kept = append(kept, v)
	}
	if !found {
		return contract.Reply{}, contract.ModelError("运行组版本不存在")
	}
	parent["versions"] = kept
	parent["lastUpdateBy"] = r.Header.Get("userid")
	parent["lasteUpadteDate"] = time.Now().Format(contract.TimeFormat)
	if err := contract.SaveDocument(r.Context(), tx, contract.VersionedModelGroupFamily, groupID, parent); err != nil {
		return contract.Reply{}, err
	}
	if err := tx.Commit(); err != nil {
		return contract.Reply{}, err
	}
	s.Record(r, "appmodelgroup.version.deleteVersion", groupID+":"+groupVersion)
	return contract.Reply{Code: "200", Data: contract.Document{"groupId": groupID, "groupVersion": groupVersion}}, nil
}

func (s Service) queryAppModelGroupVersion(r *http.Request, in contract.Document) (contract.Reply, error) {
	groupID := strings.TrimSpace(in.String("groupId"))
	groupVersion := strings.TrimSpace(in.String("groupVersion"))
	if groupID == "" {
		return contract.Reply{}, contract.ModelError("运行组ID不能为空")
	}
	app := contract.AppID(r)
	tx, err := s.DB.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return contract.Reply{}, err
	}
	defer tx.Rollback()

	parent, err := contract.FindDocument(r.Context(), tx, contract.VersionedModelGroupFamily, groupID, "groupId", app, false)
	if errors.Is(err, sql.ErrNoRows) || parent == nil {
		if legacy, lerr := contract.FindDocument(r.Context(), tx, contract.ModelGroupFamily, groupID, "id", app, false); lerr == nil && legacy != nil {
			parent = legacyGroupAsVersionedParent(legacy)
			err = nil
		}
	}
	if errors.Is(err, sql.ErrNoRows) || parent == nil {
		return contract.Reply{}, contract.ModelError("关联运行组不存在")
	}
	if err != nil {
		return contract.Reply{}, err
	}
	versions := parent.Objects("versions")
	enrich := func(v contract.Document) {
		for _, m := range v.Objects("amMembers") {
			if mv, e := s.resolveVersionedMemberModel(r.Context(), tx, app, m.String("amId"), m.String("amVersion")); e == nil {
				m["modelVersion"] = mv
			}
		}
	}
	if groupVersion != "" {
		for _, v := range versions {
			if v.String("groupVersion") == groupVersion {
				enrich(v)
				return contract.Reply{Code: "200", Data: v}, nil
			}
		}
		return contract.Reply{}, contract.ModelError("运行组版本不存在")
	}
	for _, v := range versions {
		enrich(v)
	}
	total := len(versions)
	return contract.Reply{Code: "200", Total: &total, Data: versions}, nil
}

func jsonInt64(v any) int64 {
	switch n := v.(type) {
	case int:
		return int64(n)
	case int64:
		return n
	case float64:
		return int64(n)
	case json.Number:
		parsed, _ := n.Int64()
		return parsed
	case string:
		parsed, _ := strconv.ParseInt(strings.TrimSpace(n), 10, 64)
		return parsed
	}
	return 0
}

// findModelForDeployment resolves a deployable model snapshot. When amVersion is
// specified (or when a versioned model exists in dp_appmodel_new_t), it loads that
// exact version snapshot; otherwise it falls back to legacy dp_appmodel_t.
func FindModelForDeployment(ctx context.Context, tx *sql.Tx, app, amID, requestedVersion string) (contract.Document, error) {
	requestedVersion = strings.TrimSpace(requestedVersion)
	parent, err := contract.FindDocument(ctx, tx, contract.VersionedModelFamily, amID, "amId", app, true)
	if err == nil && parent != nil {
		versions := parent.Objects("versions")
		if len(versions) > 0 {
			var chosen contract.Document
			if requestedVersion != "" {
				for _, v := range versions {
					if v.String("amVersion") == requestedVersion {
						chosen = v
						break
					}
				}
				if chosen == nil {
					return nil, sql.ErrNoRows
				}
			} else {
				latest := parent.String("latestVersion")
				for _, v := range versions {
					if v.String("amVersion") == latest {
						chosen = v
						break
					}
				}
				if chosen == nil {
					chosen = versions[len(versions)-1]
				}
			}
			flat := contract.Document{
				"amId":             amID,
				"amName":           contract.DefaultString(chosen.String("amName"), parent.String("amName")),
				"amVersion":        chosen.String("amVersion"),
				"amType":           contract.DefaultString(chosen.String("amType"), parent.String("amType")),
				"appId":            contract.DefaultString(parent.String("appId"), app),
				"share":            contract.DefaultString(parent.String("share"), "N"),
				"descInfo":         chosen.String("descInfo"),
				"steps":            chosen["steps"],
				"stepParams":       chosen["stepParams"],
				"declaredVars":     chosen["declaredVars"],
				"assAmIds":         chosen["assAmIds"],
				"defaultFlageId":   chosen.String("defaultFlageId"),
				"defaultFlageName": chosen.String("defaultFlageName"),
			}
			return flat, nil
		}
	} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	legacy, err := contract.FindDocument(ctx, tx, contract.ModelFamily, amID, "amId", app, true)
	if err != nil {
		return nil, err
	}
	if requestedVersion != "" && legacy.String("amVersion") != "" && legacy.String("amVersion") != requestedVersion {
		return nil, sql.ErrNoRows
	}
	return legacy, nil
}

// findGroupForDeployment resolves a versioned group snapshot (dp_appmodelgroup_new_t)
// by (groupId, groupVersion), falling back to latestVersion and legacy dp_appmodelgroup_t.
func FindGroupForDeployment(ctx context.Context, tx *sql.Tx, app, groupID, requestedVersion string) (contract.Document, error) {
	requestedVersion = strings.TrimSpace(requestedVersion)
	parent, err := contract.FindDocument(ctx, tx, contract.VersionedModelGroupFamily, groupID, "groupId", app, false)
	if err == nil && parent != nil {
		versions := parent.Objects("versions")
		if len(versions) > 0 {
			var chosen contract.Document
			if requestedVersion != "" {
				for _, v := range versions {
					if v.String("groupVersion") == requestedVersion {
						chosen = v
						break
					}
				}
				if chosen == nil {
					return nil, sql.ErrNoRows
				}
			} else {
				latest := parent.String("latestVersion")
				for _, v := range versions {
					if v.String("groupVersion") == latest {
						chosen = v
						break
					}
				}
				if chosen == nil {
					chosen = versions[len(versions)-1]
				}
			}
			flat := contract.Document{
				"id":               groupID,
				"groupId":          groupID,
				"groupName":        contract.DefaultString(chosen.String("groupName"), parent.String("groupName")),
				"groupVersion":     chosen.String("groupVersion"),
				"appId":            contract.DefaultString(parent.String("appId"), app),
				"serviceName":      parent.String("serviceName"),
				"microService":     parent.String("microService"),
				"amMembers":        chosen["amMembers"],
				"defaultFlageId":   chosen.String("defaultFlageId"),
				"defaultFlageName": chosen.String("defaultFlageName"),
				"descInfo":         chosen.String("descInfo"),
				"packageFile":      chosen.String("packageFile"),
				"stepParams":       chosen["stepParams"],
			}
			return flat, nil
		}
	} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	legacy, err := contract.FindDocument(ctx, tx, contract.ModelGroupFamily, groupID, "id", app, false)
	if err != nil {
		return nil, err
	}
	if requestedVersion != "" && legacy.String("groupVersion") != "" && legacy.String("groupVersion") != requestedVersion {
		return nil, sql.ErrNoRows
	}
	return legacy, nil
}

// declaredVarDefaults extracts low-priority default deployment inputs from
// 1.9.13.535 declaredVars entries.
func DeclaredVarDefaults(model contract.Document) map[string]contract.Document {
	out := map[string]contract.Document{}
	if model == nil {
		return out
	}
	for _, entry := range model.Objects("declaredVars") {
		key := contract.FirstNonEmpty(entry.String("varName"), entry.String("key"), entry.String("name"))
		if key == "" {
			continue
		}
		var rawVal any
		if v, ok := entry["defaultVal"]; ok && v != nil {
			rawVal = v
		} else if v, ok := entry["defaultValue"]; ok && v != nil {
			rawVal = v
		}
		if rawVal == nil {
			continue
		}
		rawType := contract.FirstNonEmpty(entry.String("varType"), entry.String("type"))
		varType, known := contract.NormalizeLegacyParamType(rawType)
		if !known {
			varType = contract.DefaultString(rawType, contract.ParamTypeString)
		}
		if varType == contract.ParamTypeBoolean {
			boolVal, provided, ok := contract.ParseStrictBoolValue(rawVal)
			if !provided || !ok {
				continue
			}
			out[key] = contract.Document{"key": key, "type": contract.ParamTypeBoolean, "value": boolVal}
			continue
		}
		if s, ok := rawVal.(string); ok && s == "" {
			continue
		}
		out[key] = contract.Document{"key": key, "type": varType, "value": rawVal}
	}
	return out
}

func IncrementVersionedModelDeployNum(ctx context.Context, tx *sql.Tx, app, amID, amVersion string) error {
	if amID == "" {
		return nil
	}
	// Touch only counters. Decoding the whole document through float64 can
	// alter unrelated revisions, and a stale rewrite can drop a concurrent edit.
	_, err := tx.ExecContext(ctx, `UPDATE deploy_template_versions SET payload=payload||jsonb_build_object(
 'deployNum',coalesce(nullif(payload->>'deployNum','')::bigint,0)+1,
 'versions',coalesce((SELECT jsonb_agg(CASE WHEN $3::text<>'' AND v->>'amVersion'=$3
 THEN v||jsonb_build_object('deployNum',coalesce(nullif(v->>'deployNum','')::bigint,0)+1)
 ELSE v END ORDER BY n)
 FROM jsonb_array_elements(payload->'versions') WITH ORDINALITY a(v,n)), '[]'::jsonb))
 WHERE id=$1 AND payload->>'appId'=$2`, amID, app, amVersion)
	return err
}

func IncrementVersionedGroupDeployNum(ctx context.Context, tx *sql.Tx, app, groupID, groupVersion string) error {
	if groupID == "" {
		return nil
	}
	parent, err := contract.FindDocument(ctx, tx, contract.VersionedModelGroupFamily, groupID, "groupId", app, false)
	if errors.Is(err, sql.ErrNoRows) || parent == nil {
		return nil
	}
	if err != nil {
		return err
	}
	parent["deployNum"] = jsonInt64(parent["deployNum"]) + 1
	versions := parent.Objects("versions")
	rawVersions := make([]any, len(versions))
	for i, v := range versions {
		if groupVersion != "" && v.String("groupVersion") == groupVersion {
			v["deployNum"] = jsonInt64(v["deployNum"]) + 1
		}
		rawVersions[i] = v
	}
	parent["versions"] = rawVersions
	return contract.SaveDocument(ctx, tx, contract.VersionedModelGroupFamily, groupID, parent)
}

// checkVersionedModelReferences implements Java 535 AssociationAppModel guard:
// forbids deleting a model or a specific model version while still referenced
// by any versioned or legacy AppModelGroup.
func checkVersionedModelReferences(ctx context.Context, tx *sql.Tx, app, amID, amVersion string) error {
	groups, err := loadFamilyDocsForApp(ctx, tx, contract.VersionedModelGroupFamily, app)
	if err != nil {
		return err
	}
	for _, g := range groups {
		gName := contract.DefaultString(g.String("groupName"), g.String("groupId"))
		for _, gv := range g.Objects("versions") {
			gVer := gv.String("groupVersion")
			for _, m := range gv.Objects("amMembers") {
				if m.String("amId") != amID {
					continue
				}
				mVer := strings.TrimSpace(m.String("amVersion"))
				if amVersion == "" || mVer == "" || mVer == amVersion {
					return contract.ModelError(fmt.Sprintf("模板正被运行组[%s:%s]引用，无法删除", gName, gVer))
				}
			}
		}
	}
	return nil
}

// legacyModelAsVersionedParent projects a legacy dp_appmodel_t document into the
// 1.9.13.535 dp_appmodel_new_t parent shape on read without duplicating rows in
// deployment document table.
func legacyModelAsVersionedParent(model contract.Document) contract.Document {
	amID := strings.TrimSpace(model.String("amId"))
	amVer := contract.DefaultString(model.String("amVersion"), "v1")
	amType := contract.DefaultString(model.String("amType"), "app")
	verDoc := contract.Document{
		"amId":             amID,
		"amName":           model.String("amName"),
		"amVersion":        amVer,
		"amType":           amType,
		"appId":            model.String("appId"),
		"descInfo":         model.String("descInfo"),
		"steps":            model["steps"],
		"stepParams":       model["stepParams"],
		"declaredVars":     model["declaredVars"],
		"defaultFlageId":   model.String("defaultFlageId"),
		"defaultFlageName": model.String("defaultFlageName"),
		"deployNum":        jsonInt64(model["deployNum"]),
		"createBy":         model.String("createBy"),
		"createDate":       model.String("createDate"),
		"lastUpdateBy":     contract.FirstNonEmpty(model.String("lastUpdateBy"), model.String("createBy")),
		"lasteUpadteDate":  contract.FirstNonEmpty(model.String("lasteUpadteDate"), model.String("createDate")),
	}
	return contract.Document{
		"amId":            amID,
		"amName":          model.String("amName"),
		"amType":          amType,
		"appId":           model.String("appId"),
		"appName":         contract.DefaultString(model.String("appName"), model.String("appId")),
		"share":           contract.DefaultString(model.String("share"), "N"),
		"createBy":        model.String("createBy"),
		"createDate":      model.String("createDate"),
		"lastUpdateBy":    contract.FirstNonEmpty(model.String("lastUpdateBy"), model.String("createBy")),
		"lasteUpadteDate": contract.FirstNonEmpty(model.String("lasteUpadteDate"), model.String("createDate")),
		"deployNum":       jsonInt64(model["deployNum"]),
		"latestVersion":   amVer,
		"versions":        []any{verDoc},
	}
}

// legacyGroupAsVersionedParent projects a legacy dp_appmodelgroup_t document into
// the 1.9.13.535 dp_appmodelgroup_new_t parent shape on read without duplicating
// rows in deployment document table.
func legacyGroupAsVersionedParent(group contract.Document) contract.Document {
	groupID := strings.TrimSpace(contract.FirstNonEmpty(group.String("id"), group.String("groupId")))
	groupVer := contract.DefaultString(group.String("groupVersion"), "v1")
	verDoc := contract.Document{
		"groupId":          groupID,
		"groupName":        group.String("groupName"),
		"groupVersion":     groupVer,
		"amMembers":        group["amMembers"],
		"descInfo":         group.String("descInfo"),
		"packageFile":      group.String("packageFile"),
		"defaultFlageId":   group.String("defaultFlageId"),
		"defaultFlageName": group.String("defaultFlageName"),
		"deployNum":        jsonInt64(group["deployNum"]),
		"createBy":         group.String("createBy"),
		"createDate":       contract.FirstNonEmpty(group.String("createTime"), group.String("createDate")),
		"lastUpdateBy":     contract.FirstNonEmpty(group.String("lastUpdateBy"), group.String("createBy")),
		"lasteUpadteDate":  contract.FirstNonEmpty(group.String("lastUpdateTime"), group.String("lasteUpadteDate"), group.String("createTime")),
	}
	return contract.Document{
		"id":              groupID,
		"groupId":         groupID,
		"groupName":       group.String("groupName"),
		"appId":           group.String("appId"),
		"serviceName":     group.String("serviceName"),
		"microService":    group.String("microService"),
		"createBy":        group.String("createBy"),
		"createDate":      contract.FirstNonEmpty(group.String("createTime"), group.String("createDate")),
		"lastUpdateBy":    contract.FirstNonEmpty(group.String("lastUpdateBy"), group.String("createBy")),
		"lasteUpadteDate": contract.FirstNonEmpty(group.String("lastUpdateTime"), group.String("lasteUpadteDate"), group.String("createTime")),
		"deployNum":       jsonInt64(group["deployNum"]),
		"latestVersion":   groupVer,
		"versions":        []any{verDoc},
	}
}

// A sibling edit rewrites the JSONB parent. Keep exact numbers in every
// other version, including extension fields that participate in a revision.
func versionParentForWrite(ctx context.Context, tx *sql.Tx, app, id string) (contract.Document, error) {
	var raw []byte
	if err := tx.QueryRowContext(ctx, `SELECT payload FROM deploy_template_versions WHERE id=$1 AND payload->>'appId'=$2 FOR UPDATE`, id, app).Scan(&raw); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var parent contract.Document
	if err := dec.Decode(&parent); err != nil {
		return nil, err
	}
	parent["amId"] = id
	return parent, nil
}

// A legacy save replaces the whole bridge. An earlier V1 bridge has no
// managed flag and its parameters cannot be projected by the old writer.
// A pinned group needs its bridge even before the first stack exists.
// Permit a different version only when the bound version already has an
// matching snapshot in the parent document. The legacy bridge adds share
// and omits deployNum. Neither field belongs to the deployed content.
func guardTemplateVersion(ctx context.Context, tx *sql.Tx, app, version string, deleting bool, ids ...string) error {
	if len(ids) == 0 || len(ids) == 1 && ids[0] == "" {
		return nil
	}
	var protected bool
	err := tx.QueryRowContext(ctx, `WITH parents AS (
 SELECT id,payload FROM deploy_template_versions WHERE id=ANY($1::text[])
 ), bridges AS (
 SELECT id,payload FROM deploy_templates WHERE family='dp_appmodel_t' AND id=ANY($1::text[])
 ), versions AS (
 SELECT id,jsonb_array_elements(CASE WHEN jsonb_typeof(payload->'versions')='array' THEN payload->'versions' END) d FROM parents
 ), records AS (
 SELECT payload d FROM parents UNION ALL SELECT payload FROM bridges UNION ALL SELECT d FROM versions
 ), bindings AS (
 SELECT m->>'templateId' AS id, m->>'templateVersion' AS bound_version, true AS frozen
 FROM deploy_stacks s CROSS JOIN LATERAL jsonb_array_elements(
 jsonb_build_array(s.payload)||coalesce(s.payload->'members','[]'::jsonb)) m
 WHERE s.family='dp_stack_v1' AND m->>'templateId'=ANY($1::text[])
 UNION ALL
 SELECT m->>'templateId', m->>'templateVersion', false
 FROM deploy_run_groups g CROSS JOIN LATERAL jsonb_array_elements(
 CASE WHEN jsonb_typeof(g.payload->'members')='array' THEN g.payload->'members' END) m
 WHERE g.family='dp_appgroup_t' AND m->>'templateId'=ANY($1::text[])
 UNION ALL
 SELECT m->>'templateId', m->>'templateVersion', false
 FROM deploy_run_groups g CROSS JOIN LATERAL jsonb_array_elements(
 CASE WHEN jsonb_typeof(g.payload->'versions')='array' THEN g.payload->'versions' END) v
 CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(v->'members')='array' THEN v->'members' END) m
 WHERE g.family='dp_appgroup_t' AND m->>'templateId'=ANY($1::text[])
 )
 SELECT EXISTS(SELECT FROM records WHERE coalesce(d->>'appId','') NOT IN ('',$2)
 OR d->>'v1Managed'='true' OR d ? 'v1Revisions' OR (d ? 'version' AND d ? 'parameters')
 OR d->>'readOnly'='true' OR coalesce(d->>'sourceVersionId','')<>'')
 OR EXISTS(SELECT FROM bindings b WHERE $3='' OR
 ((b.frozen OR $4) AND coalesce(b.bound_version,'') IN ('',$3)) OR
 (coalesce(b.bound_version,'')<>'' AND NOT EXISTS (
 SELECT FROM versions v LEFT JOIN bridges c ON c.id=v.id
 AND coalesce(nullif(c.payload->>'version',''),nullif(c.payload->>'amVersion',''),'v1')=b.bound_version
 WHERE v.id=b.id AND v.d->>'amVersion'=b.bound_version
 AND coalesce(nullif(v.d->>'amName',''),nullif(v.d->>'name','')) IS NOT NULL
 AND (c.id IS NULL OR (c.payload-'share'-'deployNum')=(v.d-'share'-'deployNum')))))`,
		pq.Array(ids), app, version, deleting).Scan(&protected)
	if err != nil {
		return err
	}
	if protected {
		return contract.ModelError("模板属于只读产品、由版本服务管理或已被引用，不能在旧入口改写或删除")
	}
	return nil
}
