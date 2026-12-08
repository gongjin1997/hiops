package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hiops/internal/store"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	VersionedModelPrefix      = Prefix + "/version"
	AppModelVersionPrefix     = ServicePrefix + "/appModelVersion"
	VersionedGroupPrefix      = GroupPrefix + "/version"
	AppModelGroupVersionPref  = ServicePrefix + "/appModelGroupVersion"
	versionedModelFamily      = "dp_appmodel_new_t"
	versionedModelGroupFamily = "dp_appmodelgroup_new_t"
)

func (s service) registerVersionedModels(m *http.ServeMux, access func(http.Handler) http.Handler) {
	m.Handle("POST "+VersionedModelPrefix+"/query", access(s.handle(s.queryVersionedModels)))
	m.Handle("POST "+VersionedModelPrefix+"/delete", access(s.handle(s.deleteVersionedModel)))
	m.Handle("POST "+AppModelVersionPrefix+"/save", access(s.handle(s.saveAppModelVersion)))
	m.Handle("POST "+AppModelVersionPrefix+"/delete", access(s.handle(s.deleteAppModelVersion)))
	m.Handle("POST "+AppModelVersionPrefix+"/queryVersion", access(s.handle(s.queryAppModelVersion)))

	m.Handle("POST "+VersionedGroupPrefix+"/query", access(s.handle(s.queryVersionedGroups)))
	m.Handle("POST "+VersionedGroupPrefix+"/delete", access(s.handle(s.deleteVersionedGroup)))
	m.Handle("POST "+AppModelGroupVersionPref+"/save", access(s.handle(s.saveAppModelGroupVersion)))
	m.Handle("POST "+AppModelGroupVersionPref+"/delete", access(s.handle(s.deleteAppModelGroupVersion)))
	m.Handle("POST "+AppModelGroupVersionPref+"/queryVersion", access(s.handle(s.queryAppModelGroupVersion)))
}

func loadFamilyDocsForApp(ctx context.Context, tx *sql.Tx, family, app string) ([]document, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT payload FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND payload->>'appId'=$2 ORDER BY seq DESC`,
		family, app)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []document{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var d document
		if err := json.Unmarshal(raw, &d); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func validateDeclaredVars(raw any) ([]document, error) {
	if raw == nil {
		return nil, nil
	}
	arr, ok := raw.([]any)
	if !ok {
		return nil, modelError("declaredVars 须为数组")
	}
	out := make([]document, 0, len(arr))
	for _, entry := range arr {
		m, ok := entry.(map[string]any)
		if !ok {
			return nil, modelError("declaredVars 元素格式无效")
		}
		d := document(m)
		k := strings.TrimSpace(d.string("key"))
		v := d.string("defaultVal")
		if k == "" {
			return nil, modelError("变量名不能为空")
		}
		if utf8.RuneCountInString(k) > 64 {
			return nil, modelError("变量名长度不能超过64")
		}
		if strings.TrimSpace(v) == "" {
			return nil, modelError("变量值不能为空")
		}
		if utf8.RuneCountInString(v) > 2000 {
			return nil, modelError("变量值长度不能超过2000")
		}
		out = append(out, document{"key": k, "defaultVal": v})
	}
	return out, nil
}

func (s service) queryVersionedModels(r *http.Request, in document) (reply, error) {
	app := appID(r)
	tx, err := s.db.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()

	all, err := loadFamilyDocsForApp(r.Context(), tx, versionedModelFamily, app)
	if err != nil {
		return reply{}, err
	}
	seen := make(map[string]bool, len(all))
	for _, d := range all {
		seen[d.string("amId")] = true
	}
	if legacyModels, lerr := loadFamilyDocsForApp(r.Context(), tx, modelFamily, app); lerr == nil {
		for _, m := range legacyModels {
			if id := m.string("amId"); id != "" && !seen[id] {
				all = append(all, legacyModelAsVersionedParent(m))
				seen[id] = true
			}
		}
	}
	idFilter := strings.TrimSpace(in.string("amId"))
	nameFilter := strings.ToLower(strings.TrimSpace(in.string("amName")))
	typeFilter := strings.TrimSpace(in.string("amType"))

	filtered := make([]document, 0, len(all))
	for _, d := range all {
		if idFilter != "" && d.string("amId") != idFilter {
			continue
		}
		if nameFilter != "" && !strings.Contains(strings.ToLower(d.string("amName")), nameFilter) {
			continue
		}
		if typeFilter != "" && d.string("amType") != typeFilter {
			continue
		}
		filtered = append(filtered, d)
	}
	sort.SliceStable(filtered, func(i, j int) bool {
		return filtered[i].string("lasteUpadteDate") > filtered[j].string("lasteUpadteDate")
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
		for _, v := range d.objects("versions") {
			annotateRetiredSteps(v.objects("steps"))
		}
	}
	return reply{Code: "200", Total: &total, Data: filtered[start:end]}, nil
}

func (s service) deleteVersionedModel(r *http.Request, in document) (reply, error) {
	amID := strings.TrimSpace(in.string("amId"))
	if amID == "" {
		return reply{}, modelError("模板ID不能为空")
	}
	app := appID(r)
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()

	doc, err := findDocument(r.Context(), tx, versionedModelFamily, amID, "amId", app, false)
	if errors.Is(err, sql.ErrNoRows) || doc == nil {
		return reply{}, modelError("模板不存在或无权操作")
	}
	if err != nil {
		return reply{}, err
	}
	if err := checkVersionedModelReferences(r.Context(), tx, app, amID, ""); err != nil {
		return reply{}, err
	}
	if _, err := tx.ExecContext(r.Context(),
		`DELETE FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND id=$2`, versionedModelFamily, amID); err != nil {
		return reply{}, err
	}
	// Remove bridged legacy document if present.
	_, _ = tx.ExecContext(r.Context(),
		`DELETE FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND id=$2 AND payload->>'appId'=$3`, modelFamily, amID, app)

	if err := tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "appmodel.version.delete", amID)
	return reply{Code: "200", Data: amID}, nil
}

func (s service) saveAppModelVersion(r *http.Request, in document) (reply, error) {
	app := appID(r)
	user := r.Header.Get("userid")
	now := time.Now().Format(timeFormat)

	amID := strings.TrimSpace(in.string("amId"))
	amName := strings.TrimSpace(in.string("amName"))
	amVersion := strings.TrimSpace(in.string("amVersion"))
	amType := strings.TrimSpace(in.string("amType"))
	if amType == "" {
		amType = "app"
	}
	if amName == "" && amID == "" {
		return reply{}, modelError("模板名称不能为空")
	}
	if utf8.RuneCountInString(amName) > 64 {
		return reply{}, modelError("模板名称长度不能超过64")
	}
	if amVersion == "" {
		return reply{}, modelError("版本号不能为空")
	}
	if utf8.RuneCountInString(amVersion) > 64 {
		return reply{}, modelError("版本号长度不能超过64")
	}
	steps := in.objects("steps")
	if len(steps) == 0 {
		return reply{}, modelError("步骤列表不能为空")
	}
	for _, st := range steps {
		if err := validateStep(st); err != nil {
			return reply{}, err
		}
	}
	declaredVars, err := validateDeclaredVars(in["declaredVars"])
	if err != nil {
		return reply{}, err
	}

	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()

	var parent document
	if amID == "" {
		existing, err := loadFamilyDocsForApp(r.Context(), tx, versionedModelFamily, app)
		if err != nil {
			return reply{}, err
		}
		for _, d := range existing {
			if d.string("amName") == amName {
				return reply{}, modelError("模板名称已存在")
			}
		}
		amID = uuid()
		parent = document{
			"amId":            amID,
			"amName":          amName,
			"amType":          amType,
			"appId":           app,
			"appName":         r.Header.Get("appname"),
			"share":           defaultString(in.string("share"), "N"),
			"createBy":        user,
			"createDate":      now,
			"lastUpdateBy":    user,
			"lasteUpadteDate": now,
			"deployNum":       0,
			"versions":        []any{},
		}
	} else {
		parent, err = findDocument(r.Context(), tx, versionedModelFamily, amID, "amId", app, false)
		if errors.Is(err, sql.ErrNoRows) || parent == nil {
			legacy, lerr := findDocument(r.Context(), tx, modelFamily, amID, "amId", app, false)
			if lerr == nil && legacy != nil {
				parent = legacyModelAsVersionedParent(legacy)
				err = nil
			}
		}
		if errors.Is(err, sql.ErrNoRows) || parent == nil {
			return reply{}, modelError("关联模板不存在")
		}
		if err != nil {
			return reply{}, err
		}
		if amName != "" {
			parent["amName"] = amName
		}
		if in.string("amType") != "" {
			parent["amType"] = amType
		}
		parent["lastUpdateBy"] = user
		parent["lasteUpadteDate"] = now
	}

	verDoc := document{
		"amId":            amID,
		"amName":          parent.string("amName"),
		"amVersion":       amVersion,
		"amType":          parent.string("amType"),
		"appId":           app,
		"descInfo":        in.string("descInfo"),
		"steps":           in["steps"],
		"stepParams":      in["stepParams"],
		"declaredVars":    declaredVars,
		"deployNum":       0,
		"createBy":        user,
		"createDate":      now,
		"lastUpdateBy":    user,
		"lasteUpadteDate": now,
	}

	versions := parent.objects("versions")
	replaced := false
	for i, v := range versions {
		if v.string("amVersion") == amVersion {
			verDoc["deployNum"] = v["deployNum"]
			verDoc["createBy"] = v.string("createBy")
			verDoc["createDate"] = v.string("createDate")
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

	if err := saveDocument(r.Context(), tx, versionedModelFamily, amID, parent); err != nil {
		return reply{}, err
	}
	// Bridge into legacy dp_appmodel_t so deployApp can deploy this versioned model immediately.
	legacyDoc := document{
		"amId":            amID,
		"amName":          parent.string("amName"),
		"amVersion":       amVersion,
		"amType":          parent.string("amType"),
		"appId":           app,
		"share":           parent.string("share"),
		"descInfo":        in.string("descInfo"),
		"steps":           in["steps"],
		"stepParams":      in["stepParams"],
		"declaredVars":    declaredVars,
		"createBy":        verDoc.string("createBy"),
		"createDate":      verDoc.string("createDate"),
		"lastUpdateBy":    user,
		"lasteUpadteDate": now,
	}
	if err := saveDocument(r.Context(), tx, modelFamily, amID, legacyDoc); err != nil {
		return reply{}, err
	}

	if err := tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "appmodel.version.save", amID+":"+amVersion)
	return reply{Code: "200", Data: document{"amId": amID, "amVersion": amVersion}}, nil
}

func (s service) deleteAppModelVersion(r *http.Request, in document) (reply, error) {
	amID := strings.TrimSpace(in.string("amId"))
	amVersion := strings.TrimSpace(in.string("amVersion"))
	if amID == "" || amVersion == "" {
		return reply{}, modelError("模板ID和版本号不能为空")
	}
	app := appID(r)
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()

	parent, err := findDocument(r.Context(), tx, versionedModelFamily, amID, "amId", app, false)
	if errors.Is(err, sql.ErrNoRows) || parent == nil {
		return reply{}, modelError("关联模板不存在")
	}
	if err != nil {
		return reply{}, err
	}
	if err := checkVersionedModelReferences(r.Context(), tx, app, amID, amVersion); err != nil {
		return reply{}, err
	}
	versions := parent.objects("versions")
	kept := make([]any, 0, len(versions))
	found := false
	for _, v := range versions {
		if v.string("amVersion") == amVersion {
			found = true
			continue
		}
		kept = append(kept, v)
	}
	if !found {
		return reply{}, modelError("模板版本不存在")
	}
	parent["versions"] = kept
	parent["lastUpdateBy"] = r.Header.Get("userid")
	parent["lasteUpadteDate"] = time.Now().Format(timeFormat)
	if err := saveDocument(r.Context(), tx, versionedModelFamily, amID, parent); err != nil {
		return reply{}, err
	}
	if err := tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "appmodel.version.deleteVersion", amID+":"+amVersion)
	return reply{Code: "200", Data: document{"amId": amID, "amVersion": amVersion}}, nil
}

func (s service) queryAppModelVersion(r *http.Request, in document) (reply, error) {
	amID := strings.TrimSpace(in.string("amId"))
	amVersion := strings.TrimSpace(in.string("amVersion"))
	if amID == "" {
		return reply{}, modelError("模板ID不能为空")
	}
	app := appID(r)
	tx, err := s.db.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()

	parent, err := findDocument(r.Context(), tx, versionedModelFamily, amID, "amId", app, false)
	if errors.Is(err, sql.ErrNoRows) || parent == nil {
		if legacy, lerr := findDocument(r.Context(), tx, modelFamily, amID, "amId", app, true); lerr == nil && legacy != nil {
			parent = legacyModelAsVersionedParent(legacy)
			err = nil
		}
	}
	if errors.Is(err, sql.ErrNoRows) || parent == nil {
		return reply{}, modelError("关联模板不存在")
	}
	if err != nil {
		return reply{}, err
	}
	versions := parent.objects("versions")
	for _, v := range versions {
		annotateRetiredSteps(v.objects("steps"))
	}
	if amVersion != "" {
		for _, v := range versions {
			if v.string("amVersion") == amVersion {
				return reply{Code: "200", Data: v}, nil
			}
		}
		return reply{}, modelError("模板版本不存在")
	}
	total := len(versions)
	return reply{Code: "200", Total: &total, Data: versions}, nil
}

func (s service) queryVersionedGroups(r *http.Request, in document) (reply, error) {
	app := appID(r)
	tx, err := s.db.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()

	all, err := loadFamilyDocsForApp(r.Context(), tx, versionedModelGroupFamily, app)
	if err != nil {
		return reply{}, err
	}
	seenGroups := make(map[string]bool, len(all))
	for _, d := range all {
		seenGroups[firstNonEmpty(d.string("groupId"), d.string("id"))] = true
	}
	if legacyGroups, lerr := loadFamilyDocsForApp(r.Context(), tx, modelGroupFamily, app); lerr == nil {
		for _, g := range legacyGroups {
			if gid := firstNonEmpty(g.string("id"), g.string("groupId")); gid != "" && !seenGroups[gid] {
				all = append(all, legacyGroupAsVersionedParent(g))
				seenGroups[gid] = true
			}
		}
	}
	idFilter := strings.TrimSpace(in.string("groupId"))
	if idFilter == "" {
		idFilter = strings.TrimSpace(in.string("id"))
	}
	nameFilter := strings.ToLower(strings.TrimSpace(in.string("groupName")))
	filtered := make([]document, 0, len(all))
	for _, d := range all {
		if idFilter != "" && d.string("groupId") != idFilter && d.string("id") != idFilter {
			continue
		}
		if nameFilter != "" && !strings.Contains(strings.ToLower(d.string("groupName")), nameFilter) {
			continue
		}
		filtered = append(filtered, d)
	}
	sort.SliceStable(filtered, func(i, j int) bool {
		return filtered[i].string("lasteUpadteDate") > filtered[j].string("lasteUpadteDate")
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
		for _, v := range d.objects("versions") {
			annotateRetiredSteps(v.objects("steps"))
		}
	}
	return reply{Code: "200", Total: &total, Data: filtered[start:end]}, nil
}

func (s service) deleteVersionedGroup(r *http.Request, in document) (reply, error) {
	groupID := strings.TrimSpace(in.string("groupId"))
	if groupID == "" {
		groupID = strings.TrimSpace(in.string("id"))
	}
	if groupID == "" {
		return reply{}, modelError("运行组ID不能为空")
	}
	app := appID(r)
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()

	doc, err := findDocument(r.Context(), tx, versionedModelGroupFamily, groupID, "groupId", app, false)
	if errors.Is(err, sql.ErrNoRows) || doc == nil {
		return reply{}, modelError("关联运行组不存在")
	}
	if err != nil {
		return reply{}, err
	}
	if _, err := tx.ExecContext(r.Context(),
		`DELETE FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND id=$2`, versionedModelGroupFamily, groupID); err != nil {
		return reply{}, err
	}
	_, _ = tx.ExecContext(r.Context(),
		`DELETE FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND id=$2 AND payload->>'appId'=$3`, modelGroupFamily, groupID, app)

	if err := tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "appmodelgroup.version.delete", groupID)
	return reply{Code: "200", Data: groupID}, nil
}

func (s service) resolveVersionedMemberModel(ctx context.Context, tx *sql.Tx, app, amID, amVersion string) (document, error) {
	if parent, err := findDocument(ctx, tx, versionedModelFamily, amID, "amId", app, false); err == nil && parent != nil {
		for _, v := range parent.objects("versions") {
			if amVersion == "" || v.string("amVersion") == amVersion {
				return v, nil
			}
		}
	}
	if legacy, err := findDocument(ctx, tx, modelFamily, amID, "amId", app, true); err == nil && legacy != nil {
		if amVersion == "" || legacy.string("amVersion") == amVersion {
			return legacy, nil
		}
	}
	return nil, sql.ErrNoRows
}

func (s service) saveAppModelGroupVersion(r *http.Request, in document) (reply, error) {
	app := appID(r)
	user := r.Header.Get("userid")
	now := time.Now().Format(timeFormat)

	groupID := strings.TrimSpace(in.string("groupId"))
	groupName := strings.TrimSpace(in.string("groupName"))
	groupVersion := strings.TrimSpace(in.string("groupVersion"))
	if groupName == "" {
		return reply{}, modelError("运行组名称不能为空")
	}
	if utf8.RuneCountInString(groupName) > 64 {
		return reply{}, modelError("运行组名称长度不能超过64")
	}
	if groupVersion == "" {
		return reply{}, modelError("版本号不能为空")
	}
	if utf8.RuneCountInString(groupVersion) > 64 {
		return reply{}, modelError("运行组版本长度不能超过64")
	}
	members := in.objects("amMembers")
	if len(members) == 0 || len(members) > 100 {
		return reply{}, modelError("模板成员数量超过允许范围（1 - 100）")
	}
	if utf8.RuneCountInString(in.string("descInfo")) > 256 {
		return reply{}, modelError("描述文字长度不能超过256")
	}

	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()

	for _, member := range members {
		mID := strings.TrimSpace(member.string("amId"))
		mVer := strings.TrimSpace(member.string("amVersion"))
		if _, err := s.resolveVersionedMemberModel(r.Context(), tx, app, mID, mVer); err != nil {
			return reply{}, modelError(fmt.Sprintf("关联基础模板%s/%s/%s不存在", member.string("aliaName"), mID, mVer))
		}
	}

	var parent document
	if groupID == "" {
		existing, err := loadFamilyDocsForApp(r.Context(), tx, versionedModelGroupFamily, app)
		if err != nil {
			return reply{}, err
		}
		for _, g := range existing {
			if g.string("groupName") == groupName {
				return reply{}, modelError("运行组名称已存在")
			}
		}
		groupID = uuid()
		parent = document{
			"id":              groupID,
			"groupId":         groupID,
			"groupName":       groupName,
			"appId":           app,
			"appName":         r.Header.Get("appname"),
			"serviceName":     in.string("serviceName"),
			"microService":    in.string("microService"),
			"createBy":        user,
			"createDate":      now,
			"lastUpdateBy":    user,
			"lasteUpadteDate": now,
			"deployNum":       0,
			"versions":        []any{},
		}
	} else {
		parent, err = findDocument(r.Context(), tx, versionedModelGroupFamily, groupID, "groupId", app, false)
		if errors.Is(err, sql.ErrNoRows) || parent == nil {
			if legacy, lerr := findDocument(r.Context(), tx, modelGroupFamily, groupID, "id", app, false); lerr == nil && legacy != nil {
				parent = legacyGroupAsVersionedParent(legacy)
				err = nil
			}
		}
		if errors.Is(err, sql.ErrNoRows) || parent == nil {
			return reply{}, modelError("关联运行组不存在")
		}
		if err != nil {
			return reply{}, err
		}
		parent["groupName"] = groupName
		parent["lastUpdateBy"] = user
		parent["lasteUpadteDate"] = now
	}

	verDoc := document{
		"groupId":          groupID,
		"groupName":        groupName,
		"groupVersion":     groupVersion,
		"amMembers":        in["amMembers"],
		"descInfo":         in.string("descInfo"),
		"packageFile":      in.string("packageFile"),
		"defaultFlageId":   in.string("defaultFlageId"),
		"defaultFlageName": in.string("defaultFlageName"),
		"stepParams":       in["stepParams"],
		"deployNum":        0,
		"createBy":         user,
		"createDate":       now,
		"lastUpdateBy":     user,
		"lasteUpadteDate":  now,
	}

	versions := parent.objects("versions")
	replaced := false
	for i, v := range versions {
		if v.string("groupVersion") == groupVersion {
			verDoc["deployNum"] = v["deployNum"]
			verDoc["createBy"] = v.string("createBy")
			verDoc["createDate"] = v.string("createDate")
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

	if err := saveDocument(r.Context(), tx, versionedModelGroupFamily, groupID, parent); err != nil {
		return reply{}, err
	}
	// Bridge into legacy dp_appmodelgroup_t for seamless appModelGroup/deploy execution.
	legacyGroup := document{
		"id":               groupID,
		"groupName":        groupName,
		"groupVersion":     groupVersion,
		"appId":            app,
		"serviceName":      parent.string("serviceName"),
		"microService":     parent.string("microService"),
		"amMembers":        in["amMembers"],
		"defaultFlageId":   in.string("defaultFlageId"),
		"defaultFlageName": in.string("defaultFlageName"),
		"descInfo":         in.string("descInfo"),
		"packageFile":      in.string("packageFile"),
		"createBy":         verDoc.string("createBy"),
		"createDate":       verDoc.string("createDate"),
		"lastUpdateBy":     user,
		"lasteUpadteDate":  now,
	}
	if err := saveDocument(r.Context(), tx, modelGroupFamily, groupID, legacyGroup); err != nil {
		return reply{}, err
	}

	if err := tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "appmodelgroup.version.save", groupID+":"+groupVersion)
	return reply{Code: "200", Data: document{"groupId": groupID, "groupVersion": groupVersion}}, nil
}

func (s service) deleteAppModelGroupVersion(r *http.Request, in document) (reply, error) {
	groupID := strings.TrimSpace(in.string("groupId"))
	groupVersion := strings.TrimSpace(in.string("groupVersion"))
	if groupID == "" || groupVersion == "" {
		return reply{}, modelError("运行组ID和版本号不能为空")
	}
	app := appID(r)
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()

	parent, err := findDocument(r.Context(), tx, versionedModelGroupFamily, groupID, "groupId", app, false)
	if errors.Is(err, sql.ErrNoRows) || parent == nil {
		return reply{}, modelError("关联运行组不存在")
	}
	if err != nil {
		return reply{}, err
	}
	versions := parent.objects("versions")
	kept := make([]any, 0, len(versions))
	found := false
	for _, v := range versions {
		if v.string("groupVersion") == groupVersion {
			found = true
			continue
		}
		kept = append(kept, v)
	}
	if !found {
		return reply{}, modelError("运行组版本不存在")
	}
	parent["versions"] = kept
	parent["lastUpdateBy"] = r.Header.Get("userid")
	parent["lasteUpadteDate"] = time.Now().Format(timeFormat)
	if err := saveDocument(r.Context(), tx, versionedModelGroupFamily, groupID, parent); err != nil {
		return reply{}, err
	}
	if err := tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "appmodelgroup.version.deleteVersion", groupID+":"+groupVersion)
	return reply{Code: "200", Data: document{"groupId": groupID, "groupVersion": groupVersion}}, nil
}

func (s service) queryAppModelGroupVersion(r *http.Request, in document) (reply, error) {
	groupID := strings.TrimSpace(in.string("groupId"))
	groupVersion := strings.TrimSpace(in.string("groupVersion"))
	if groupID == "" {
		return reply{}, modelError("运行组ID不能为空")
	}
	app := appID(r)
	tx, err := s.db.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()

	parent, err := findDocument(r.Context(), tx, versionedModelGroupFamily, groupID, "groupId", app, false)
	if errors.Is(err, sql.ErrNoRows) || parent == nil {
		if legacy, lerr := findDocument(r.Context(), tx, modelGroupFamily, groupID, "id", app, false); lerr == nil && legacy != nil {
			parent = legacyGroupAsVersionedParent(legacy)
			err = nil
		}
	}
	if errors.Is(err, sql.ErrNoRows) || parent == nil {
		return reply{}, modelError("关联运行组不存在")
	}
	if err != nil {
		return reply{}, err
	}
	versions := parent.objects("versions")
	enrich := func(v document) {
		for _, m := range v.objects("amMembers") {
			if mv, e := s.resolveVersionedMemberModel(r.Context(), tx, app, m.string("amId"), m.string("amVersion")); e == nil {
				m["modelVersion"] = mv
			}
		}
	}
	if groupVersion != "" {
		for _, v := range versions {
			if v.string("groupVersion") == groupVersion {
				enrich(v)
				return reply{Code: "200", Data: v}, nil
			}
		}
		return reply{}, modelError("运行组版本不存在")
	}
	for _, v := range versions {
		enrich(v)
	}
	total := len(versions)
	return reply{Code: "200", Total: &total, Data: versions}, nil
}

func defaultString(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return strings.TrimSpace(v)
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
func findModelForDeployment(ctx context.Context, tx *sql.Tx, app, amID, requestedVersion string) (document, error) {
	requestedVersion = strings.TrimSpace(requestedVersion)
	parent, err := findDocument(ctx, tx, versionedModelFamily, amID, "amId", app, true)
	if err == nil && parent != nil {
		versions := parent.objects("versions")
		if len(versions) > 0 {
			var chosen document
			if requestedVersion != "" {
				for _, v := range versions {
					if v.string("amVersion") == requestedVersion {
						chosen = v
						break
					}
				}
				if chosen == nil {
					return nil, sql.ErrNoRows
				}
			} else {
				latest := parent.string("latestVersion")
				for _, v := range versions {
					if v.string("amVersion") == latest {
						chosen = v
						break
					}
				}
				if chosen == nil {
					chosen = versions[len(versions)-1]
				}
			}
			flat := document{
				"amId":             amID,
				"amName":           defaultString(chosen.string("amName"), parent.string("amName")),
				"amVersion":        chosen.string("amVersion"),
				"amType":           defaultString(chosen.string("amType"), parent.string("amType")),
				"appId":            defaultString(parent.string("appId"), app),
				"share":            defaultString(parent.string("share"), "N"),
				"descInfo":         chosen.string("descInfo"),
				"steps":            chosen["steps"],
				"stepParams":       chosen["stepParams"],
				"declaredVars":     chosen["declaredVars"],
				"assAmIds":         chosen["assAmIds"],
				"defaultFlageId":   chosen.string("defaultFlageId"),
				"defaultFlageName": chosen.string("defaultFlageName"),
			}
			return flat, nil
		}
	} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	legacy, err := findDocument(ctx, tx, modelFamily, amID, "amId", app, true)
	if err != nil {
		return nil, err
	}
	if requestedVersion != "" && legacy.string("amVersion") != "" && legacy.string("amVersion") != requestedVersion {
		return nil, sql.ErrNoRows
	}
	return legacy, nil
}

// findGroupForDeployment resolves a versioned group snapshot (dp_appmodelgroup_new_t)
// by (groupId, groupVersion), falling back to latestVersion and legacy dp_appmodelgroup_t.
func findGroupForDeployment(ctx context.Context, tx *sql.Tx, app, groupID, requestedVersion string) (document, error) {
	requestedVersion = strings.TrimSpace(requestedVersion)
	parent, err := findDocument(ctx, tx, versionedModelGroupFamily, groupID, "groupId", app, false)
	if err == nil && parent != nil {
		versions := parent.objects("versions")
		if len(versions) > 0 {
			var chosen document
			if requestedVersion != "" {
				for _, v := range versions {
					if v.string("groupVersion") == requestedVersion {
						chosen = v
						break
					}
				}
				if chosen == nil {
					return nil, sql.ErrNoRows
				}
			} else {
				latest := parent.string("latestVersion")
				for _, v := range versions {
					if v.string("groupVersion") == latest {
						chosen = v
						break
					}
				}
				if chosen == nil {
					chosen = versions[len(versions)-1]
				}
			}
			flat := document{
				"id":               groupID,
				"groupId":          groupID,
				"groupName":        defaultString(chosen.string("groupName"), parent.string("groupName")),
				"groupVersion":     chosen.string("groupVersion"),
				"appId":            defaultString(parent.string("appId"), app),
				"serviceName":      parent.string("serviceName"),
				"microService":     parent.string("microService"),
				"amMembers":        chosen["amMembers"],
				"defaultFlageId":   chosen.string("defaultFlageId"),
				"defaultFlageName": chosen.string("defaultFlageName"),
				"descInfo":         chosen.string("descInfo"),
				"packageFile":      chosen.string("packageFile"),
				"stepParams":       chosen["stepParams"],
			}
			return flat, nil
		}
	} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	legacy, err := findDocument(ctx, tx, modelGroupFamily, groupID, "id", app, false)
	if err != nil {
		return nil, err
	}
	if requestedVersion != "" && legacy.string("groupVersion") != "" && legacy.string("groupVersion") != requestedVersion {
		return nil, sql.ErrNoRows
	}
	return legacy, nil
}

// declaredVarDefaults extracts low-priority default deployment inputs from
// 1.9.13.535 declaredVars entries.
func declaredVarDefaults(model document) map[string]document {
	out := map[string]document{}
	if model == nil {
		return out
	}
	for _, entry := range model.objects("declaredVars") {
		key := firstNonEmpty(entry.string("varName"), entry.string("key"), entry.string("name"))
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
		if s, ok := rawVal.(string); ok && s == "" {
			continue
		}
		varType := defaultString(entry.string("varType"), "string")
		out[key] = document{"key": key, "type": varType, "value": rawVal}
	}
	return out
}

func incrementVersionedModelDeployNum(ctx context.Context, tx *sql.Tx, app, amID, amVersion string) error {
	if amID == "" {
		return nil
	}
	parent, err := findDocument(ctx, tx, versionedModelFamily, amID, "amId", app, false)
	if errors.Is(err, sql.ErrNoRows) || parent == nil {
		return nil
	}
	if err != nil {
		return err
	}
	parent["deployNum"] = jsonInt64(parent["deployNum"]) + 1
	versions := parent.objects("versions")
	rawVersions := make([]any, len(versions))
	for i, v := range versions {
		if amVersion != "" && v.string("amVersion") == amVersion {
			v["deployNum"] = jsonInt64(v["deployNum"]) + 1
		}
		rawVersions[i] = v
	}
	parent["versions"] = rawVersions
	return saveDocument(ctx, tx, versionedModelFamily, amID, parent)
}

func incrementVersionedGroupDeployNum(ctx context.Context, tx *sql.Tx, app, groupID, groupVersion string) error {
	if groupID == "" {
		return nil
	}
	parent, err := findDocument(ctx, tx, versionedModelGroupFamily, groupID, "groupId", app, false)
	if errors.Is(err, sql.ErrNoRows) || parent == nil {
		return nil
	}
	if err != nil {
		return err
	}
	parent["deployNum"] = jsonInt64(parent["deployNum"]) + 1
	versions := parent.objects("versions")
	rawVersions := make([]any, len(versions))
	for i, v := range versions {
		if groupVersion != "" && v.string("groupVersion") == groupVersion {
			v["deployNum"] = jsonInt64(v["deployNum"]) + 1
		}
		rawVersions[i] = v
	}
	parent["versions"] = rawVersions
	return saveDocument(ctx, tx, versionedModelGroupFamily, groupID, parent)
}

// checkVersionedModelReferences implements Java 535 AssociationAppModel guard:
// forbids deleting a model or a specific model version while still referenced
// by any versioned or legacy AppModelGroup.
func checkVersionedModelReferences(ctx context.Context, tx *sql.Tx, app, amID, amVersion string) error {
	groups, err := loadFamilyDocsForApp(ctx, tx, versionedModelGroupFamily, app)
	if err != nil {
		return err
	}
	for _, g := range groups {
		gName := defaultString(g.string("groupName"), g.string("groupId"))
		for _, gv := range g.objects("versions") {
			gVer := gv.string("groupVersion")
			for _, m := range gv.objects("amMembers") {
				if m.string("amId") != amID {
					continue
				}
				mVer := strings.TrimSpace(m.string("amVersion"))
				if amVersion == "" || mVer == "" || mVer == amVersion {
					return modelError(fmt.Sprintf("模板正被运行组[%s:%s]引用，无法删除", gName, gVer))
				}
			}
		}
	}
	return nil
}

// legacyModelAsVersionedParent projects a legacy dp_appmodel_t document into the
// 1.9.13.535 dp_appmodel_new_t parent shape on read without duplicating rows in
// deployment document table.
func legacyModelAsVersionedParent(model document) document {
	amID := strings.TrimSpace(model.string("amId"))
	amVer := defaultString(model.string("amVersion"), "v1")
	amType := defaultString(model.string("amType"), "app")
	verDoc := document{
		"amId":             amID,
		"amName":           model.string("amName"),
		"amVersion":        amVer,
		"amType":           amType,
		"appId":            model.string("appId"),
		"descInfo":         model.string("descInfo"),
		"steps":            model["steps"],
		"stepParams":       model["stepParams"],
		"declaredVars":     model["declaredVars"],
		"defaultFlageId":   model.string("defaultFlageId"),
		"defaultFlageName": model.string("defaultFlageName"),
		"deployNum":        jsonInt64(model["deployNum"]),
		"createBy":         model.string("createBy"),
		"createDate":       model.string("createDate"),
		"lastUpdateBy":     firstNonEmpty(model.string("lastUpdateBy"), model.string("createBy")),
		"lasteUpadteDate":  firstNonEmpty(model.string("lasteUpadteDate"), model.string("createDate")),
	}
	return document{
		"amId":            amID,
		"amName":          model.string("amName"),
		"amType":          amType,
		"appId":           model.string("appId"),
		"appName":         defaultString(model.string("appName"), model.string("appId")),
		"share":           defaultString(model.string("share"), "N"),
		"createBy":        model.string("createBy"),
		"createDate":      model.string("createDate"),
		"lastUpdateBy":    firstNonEmpty(model.string("lastUpdateBy"), model.string("createBy")),
		"lasteUpadteDate": firstNonEmpty(model.string("lasteUpadteDate"), model.string("createDate")),
		"deployNum":       jsonInt64(model["deployNum"]),
		"latestVersion":   amVer,
		"versions":        []any{verDoc},
	}
}

// legacyGroupAsVersionedParent projects a legacy dp_appmodelgroup_t document into
// the 1.9.13.535 dp_appmodelgroup_new_t parent shape on read without duplicating
// rows in deployment document table.
func legacyGroupAsVersionedParent(group document) document {
	groupID := strings.TrimSpace(firstNonEmpty(group.string("id"), group.string("groupId")))
	groupVer := defaultString(group.string("groupVersion"), "v1")
	verDoc := document{
		"groupId":          groupID,
		"groupName":        group.string("groupName"),
		"groupVersion":     groupVer,
		"amMembers":        group["amMembers"],
		"descInfo":         group.string("descInfo"),
		"packageFile":      group.string("packageFile"),
		"defaultFlageId":   group.string("defaultFlageId"),
		"defaultFlageName": group.string("defaultFlageName"),
		"deployNum":        jsonInt64(group["deployNum"]),
		"createBy":         group.string("createBy"),
		"createDate":       firstNonEmpty(group.string("createTime"), group.string("createDate")),
		"lastUpdateBy":     firstNonEmpty(group.string("lastUpdateBy"), group.string("createBy")),
		"lasteUpadteDate":  firstNonEmpty(group.string("lastUpdateTime"), group.string("lasteUpadteDate"), group.string("createTime")),
	}
	return document{
		"id":              groupID,
		"groupId":         groupID,
		"groupName":       group.string("groupName"),
		"appId":           group.string("appId"),
		"serviceName":     group.string("serviceName"),
		"microService":    group.string("microService"),
		"createBy":        group.string("createBy"),
		"createDate":      firstNonEmpty(group.string("createTime"), group.string("createDate")),
		"lastUpdateBy":    firstNonEmpty(group.string("lastUpdateBy"), group.string("createBy")),
		"lasteUpadteDate": firstNonEmpty(group.string("lastUpdateTime"), group.string("lasteUpadteDate"), group.string("createTime")),
		"deployNum":       jsonInt64(group["deployNum"]),
		"latestVersion":   groupVer,
		"versions":        []any{verDoc},
	}
}
