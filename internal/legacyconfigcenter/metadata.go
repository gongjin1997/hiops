package legacyconfigcenter

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// MetadataIntegration is the platform-managed connection to the existing IAM
// and CMDB providers. Responses are the payload objects returned by SendAPIByIAM.
type MetadataIntegration interface {
	EnterpriseList(context.Context) (map[string]any, error)
	ProjectList(context.Context, ProjectQuery) (map[string]any, error)
	BaseData(context.Context, string, string) (map[string]any, error)
	EnqueueCMDB(context.Context, string, string, map[string]any) error
}

// ProjectQuery contains the original zero-based page and URL-encoded condition.
type ProjectQuery struct {
	Enterprise string
	Condition  string
	Page       int32
	Size       int32
}

func metadataRoutes() []route {
	return []route{
		{"POST", MetadataPrefix + "/query", "", false, queryMetadata},
		{"POST", MetadataPrefix + "/query2", "", false, queryMetadata2},
		{"POST", MetadataPrefix + "/save", "", true, saveMetadata},
		{"POST", MetadataPrefix + "/delete", "", true, deleteMetadata},
		{"POST", MetadataPrefix + "/update", "", true, updateMetadata},
		{"POST", MetadataPrefix + "/enterpriseList", "", false, enterpriseList},
		{"GET", MetadataPrefix + "/projectList", "", false, projectList},
		{"POST", MetadataPrefix + "/pushCmdb", "", false, pushCMDB},
		{"POST", MetadataPrefix + "/syscIAMBaseData", "", false, syncIAM},
	}
}

func metadataTerms(s *request) document {
	return document{"sourceParentId": s.body["parentId"], "sourceType": s.body["sourceType"], "sourceName": s.body["sourceName"]}
}

func queryMetadata(s *request) document {
	parent := text(s.body["parentId"])
	if parent == "" {
		return fail("参数parentId不能为空")
	}
	rows, err := find(s.ctx, s.db, metadata, metadataTerms(s), false, 0, searchLimit)
	if err != nil {
		return daoFailure("业务", "查找")
	}
	sourceVal := text(s.body["sourceVal"])
	roots := make([]document, 0, len(rows))
	for _, row := range rows {
		if sourceVal != "" && object(row["sourceObj"]) == nil {
			return nullFailure("业务")
		}
		if sourceVal == "" || text(object(row["sourceObj"])["data"]) == sourceVal {
			roots = append(roots, row)
		}
	}
	recursive := legacyTrue(s.body["queryAllFlage"])
	tree, problem := metadataTree(s, roots, recursive, map[string]bool{})
	if problem != nil {
		return problem
	}
	return withData(tree)
}

func metadataTree(s *request, rows []document, recursive bool, path map[string]bool) (document, document) {
	tree := document{}
	for _, row := range rows {
		row = entity(metadata, row)
		id := text(row["sourceId"])
		if id == "" || path[id] {
			return nil, nullFailure("业务")
		}
		children, err := find(s.ctx, s.db, metadata, document{"sourceParentId": id}, false, 0, searchLimit)
		if err != nil {
			return nil, daoFailure("业务", "查找")
		}
		if recursive {
			path[id] = true
			subtree, problem := metadataTree(s, children, true, path)
			delete(path, id)
			if problem != nil {
				return nil, problem
			}
			row["childs"] = subtree
		} else {
			for i, child := range children {
				children[i] = entity(metadata, child)
			}
			row["childs"] = children
		}
		tree[id] = row
	}
	return tree, nil
}

func queryMetadata2(s *request) document {
	parent := text(s.body["parentId"])
	if parent == "" {
		return fail("参数parentId不能为空")
	}
	if strings.TrimSpace(parent) == "" {
		return withData(document{})
	}
	srcType, srcName := s.body["sourceType"], s.body["sourceName"]
	criteria := document{}
	for k, v := range map[string]any{"sourceType": srcType, "sourceName": srcName} {
		if strings.TrimSpace(text(v)) != "" {
			criteria[k] = v
		}
	}
	var rows []document
	if len(criteria) > 0 {
		// The released Elasticsearch bool query has must terms and optional should
		// terms when sourceType or sourceName is given.
		var err error
		rows, err = find(s.ctx, s.db, metadata, criteria, false, 0, searchLimit)
		if err != nil {
			return daoFailure("业务", "查找")
		}
	} else {
		direct := document{"sourceParentId": parent}
		if v := text(s.body["sourceVal"]); strings.TrimSpace(v) != "" {
			direct["sourceObj.data"] = v
		}
		first, err := find(s.ctx, s.db, metadata, direct, false, 0, searchLimit)
		if err != nil {
			return daoFailure("业务", "查找")
		}
		rest, err := find(s.ctx, s.db, metadata, document{"sourceGrandId": parent}, false, 0, searchLimit)
		if err != nil {
			return daoFailure("业务", "查找")
		}
		seen := map[string]bool{}
		for _, row := range append(first, rest...) {
			id := text(row["sourceId"])
			if !seen[id] {
				rows = append(rows, row)
				seen[id] = true
			}
		}
		sort.SliceStable(rows, func(i, j int) bool { return text(rows[i]["createDate"]) > text(rows[j]["createDate"]) })
		rows = rows[:min(len(rows), searchLimit)]
	}
	out := document{}
	for _, row := range rows {
		if text(row["sourceParentId"]) == parent {
			row = entity(metadata, row)
			row["childs"] = []document{}
			out[text(row["sourceId"])] = row
		}
	}
	for _, row := range rows {
		parentID := text(row["sourceParentId"])
		if parentID == parent {
			continue
		}
		if root := object(out[parentID]); root != nil {
			root["childs"] = append(root["childs"].([]document), entity(metadata, row))
		}
	}
	return withData(out)
}

func metaPayload(s *request) document {
	return document{"sourceName": stringField(s.body["sourceName"]), "appId": s.app,
		"sourceType": stringField(s.body["sourceType"]), "isUsed": stringField(s.body["isUsed"]), "isShare": stringField(s.body["isShare"]),
		"sourceObj": object(s.body["sourceObj"]), "sourceParentId": stringField(s.body["parentId"]),
		"lastUpdateBy": s.actor, "lastUpdateDate": s.now}
}

func checkMeta(row document) document {
	name, typ := text(row["sourceName"]), text(row["sourceType"])
	if name == "" || utf16Len(name) > 32 {
		return fail("请求参数sName为空或长度超过32个字符!")
	}
	if typ == "" || utf16Len(typ) > 32 {
		return fail("请求参数sType为空或长度超过32个字符!")
	}
	for _, flag := range []string{"isUsed", "isShare"} {
		if row[flag] != "yes" {
			row[flag] = "no"
		}
	}
	value := object(row["sourceObj"])
	if len(value) == 0 {
		return fail("请求参数sObj不能为空!")
	}
	data := text(value["data"])
	if data == "" || utf16Len(data) > 32 {
		return fail("请求参数data为空或长度超过32个字符!")
	}
	return nil
}

func saveMetadata(s *request) document {
	payload := metaPayload(s)
	id, parent := uuid(), text(s.body["parentId"])
	payload["sourceId"], payload["createBy"], payload["createDate"], payload["type"] = id, s.actor, s.now, "0"
	payload["sourceParentCode"] = stringField(s.body["parentCode"])
	if parent == "default" {
		payload["sourceGrandId"], payload["sourceGrandCode"] = "", ""
	} else {
		if s.body["parentId"] == nil {
			return fail("初始化数据执行异常!sourceId is marked non-null but is null")
		}
		row, err := get(s.ctx, s.db, metadata, parent)
		if err != nil {
			return daoFailure("初始化", "查找")
		}
		if row == nil {
			return fail("父节点不存在")
		}
		payload["sourceGrandId"], payload["sourceGrandCode"] = row["sourceParentId"], row["sourceParentCode"]
	}
	if problem := checkMeta(payload); problem != nil {
		return problem
	}
	rows, err := find(s.ctx, s.db, metadata, document{}, false, 0, searchLimit)
	if err != nil {
		return daoFailure("before", "查找")
	}
	for _, row := range rows {
		if row["sourceParentId"] == nil {
			return nullFailure("before")
		}
		underSame := text(row["sourceParentId"]) == parent
		if underSame && text(row["sourceName"]) == text(payload["sourceName"]) {
			return fail("当前节点下已经存在相同名称的数据!")
		}
		value := object(row["sourceObj"])
		if value == nil {
			return nullFailure("before")
		}
		if underSame && value["data"] == nil {
			return nullFailure("before")
		}
		if underSame && text(value["data"]) == text(object(payload["sourceObj"])["data"]) && text(row["sourceType"]) == text(payload["sourceType"]) {
			return fail("当前节点下已经存在相同类型和取值的数据!")
		}
	}
	if err := insert(s.ctx, s.db, metadata, normalized(payload)); err != nil {
		return document{"code": "201", "msg": "保存基础数据信息失败!更新失败", "data": id}
	}
	return withData(id)
}

func updateMetadata(s *request) document {
	payload := metaPayload(s)
	if problem := checkMeta(payload); problem != nil {
		return problem
	}
	id := text(s.body["sourceId"])
	if id == "" {
		return fail("请求参数sourceId不能为空!")
	}
	row, err := get(s.ctx, s.db, metadata, id)
	if err != nil {
		return daoFailure("before", "查找")
	}
	if row == nil {
		return fail("sourceId为" + id + "查询的数据条目不存在")
	}
	if err := patch(s.ctx, s.db, metadata, id, payload); err != nil {
		return fail("修改元数据条目信息失败!更新失败")
	}
	return success()
}

func deleteMetadata(s *request) document {
	id := text(s.body["sourceId"])
	if id == "" {
		return fail("数据项的sourceId不能为空!")
	}
	return deleteMetaTree(s, id, map[string]bool{})
}

func deleteMetaTree(s *request, id string, seen map[string]bool) document {
	if id == "" || seen[id] {
		return success()
	}
	seen[id] = true
	if err := remove(s.ctx, s.db, metadata, document{"sourceId": id}); err != nil {
		return daoFailure("业务", "删除")
	}
	children, err := find(s.ctx, s.db, metadata, document{"sourceParentId": id}, false, 0, searchLimit)
	if err != nil {
		return daoFailure("业务", "查找")
	}
	for _, row := range children {
		if result := deleteMetaTree(s, text(row["sourceId"]), seen); result["code"] != "200" {
			return result
		}
	}
	return success()
}

func legacyTrue(raw any) bool {
	text := strings.ToLower(text(raw))
	return text == "true" || text == "1" || text == "y" || text == "t"
}

func projectList(s *request) document {
	condition, ok := s.body["condition"]
	if !ok || condition == nil {
		return nullFailure("初始化")
	}
	page, size := int32(0), int32(10)
	values := map[string]*int32{"page": &page, "size": &size}
	for _, key := range []string{"page", "size"} {
		if raw := text(s.body[key]); raw != "" {
			value, err := strconv.ParseInt(raw, 10, 32)
			if err != nil {
				return fail(fmt.Sprintf("初始化数据执行异常!For input string: %q", raw))
			}
			*values[key] = int32(value)
			if key == "page" {
				page--
			}
		}
	}
	enterprise := text(s.body["enterprise"])
	if enterprise == "" {
		return fail("企业id不能为空")
	}
	if s.options.External == nil {
		return fail("IAM 集成未配置")
	}
	q := ProjectQuery{Enterprise: enterprise, Condition: javaURLEncode(text(condition)), Page: page, Size: size}
	result, err := s.options.External.ProjectList(s.ctx, q)
	if problem := externalFailure(result, err); problem != nil {
		return problem
	}
	if firstValue(text(s.body["simplify"]), "1") == "1" {
		for _, project := range array(result["data"]) {
			row := object(project)
			if row == nil {
				continue
			}
			attrs := object(row["attributes"])
			if attrs == nil {
				row["name"], row["name_en"] = "", ""
				continue
			}
			delete(row, "attributes")
			row["name"], row["name_en"] = attrs["name"], attrs["name_en"]
		}
	}
	result["code"] = "200"
	return result
}

func javaURLEncode(text string) string {
	return strings.NewReplacer("~", "%7E", "%2A", "*").Replace(url.QueryEscape(text))
}

func enterpriseList(s *request) document {
	if s.options.External == nil {
		return fail("IAM 集成未配置")
	}
	result, err := s.options.External.EnterpriseList(s.ctx)
	if problem := externalFailure(result, err); problem != nil {
		return problem
	}
	records := array(result["data"])
	if records == nil {
		return nullFailure("业务")
	}
	out := make([]document, 0, len(records))
	for _, record := range records {
		row := object(record)
		if row == nil {
			return nullFailure("业务")
		}
		attrs := object(row["attributes"])
		next := document{"type": "module_data"}
		if attrs == nil {
			next["attribute"] = document{}
		} else {
			next["attributes"] = document{"id": attrs["name"], "name": attrs["display_name_cn"]}
		}
		out = append(out, next)
	}
	value := withData(out)
	if meta := result["meta"]; meta != nil {
		value["meta"] = meta
	}
	return value
}

func externalFailure(result document, err error) document {
	if err != nil {
		return fail("业务执行失败!" + err.Error())
	}
	if result == nil {
		return nullFailure("业务")
	}
	if reason := text(result["error"]); reason != "" {
		return fail(reason)
	}
	return nil
}

func pushCMDB(s *request) document {
	id := text(s.body["sourceId"])
	if id == "" {
		return fail("参数sourceId不能为空")
	}
	root, err := get(s.ctx, s.db, metadata, id)
	if err != nil {
		return daoFailure("业务", "查找")
	}
	if root == nil || object(root["sourceObj"]) == nil {
		return nullFailure("业务")
	}
	root = entity(metadata, root)
	root["data"] = object(root["sourceObj"])["data"]
	regions, err := find(s.ctx, s.db, metadata, document{"sourceGrandId": id}, false, 0, searchLimit)
	if err != nil {
		return daoFailure("业务", "查找")
	}
	regionSet, securitySet := map[string]document{}, map[string]document{}
	for _, region := range regions {
		data := object(region["sourceObj"])
		if data == nil || data["data"] == nil {
			return nullFailure("业务")
		}
		region["data"], region["belong"] = data["data"], root["data"]
		regionSet[text(region["data"])] = region
		security, err := find(s.ctx, s.db, metadata, document{"sourceParentId": region["sourceId"], "sourceType": "security_domain"}, false, 0, searchLimit)
		if err != nil {
			return daoFailure("业务", "查找")
		}
		for _, record := range security {
			data := object(record["sourceObj"])
			if data == nil {
				return nullFailure("业务")
			}
			key := javaText(region["data"]) + "#" + javaText(data["data"])
			record["data"], record["belong"] = data["data"], key
			securitySet[key] = record
		}
	}
	publish := s.options.PushCMDB
	if publish == nil && s.options.External != nil {
		publish = s.options.External.EnqueueCMDB
	}
	if publish == nil {
		return fail("CMDB 集成未配置")
	}
	payload := document{"enterprise": root, "region": sortedDocuments(regionSet), "security": sortedDocuments(securitySet)}
	if err := publish(s.ctx, s.app, s.http.Header.Get("userid"), payload); err != nil {
		return fail("业务执行失败!" + err.Error())
	}
	return success()
}

func sortedDocuments(records map[string]document) []document {
	keys := make([]string, 0, len(records))
	for key := range records {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]document, 0, len(keys))
	for _, key := range keys {
		out = append(out, records[key])
	}
	return out
}

func syncIAM(s *request) document {
	enterprise := firstValue(s.headers["enterprise"], s.options.DefaultEnterprise)
	if enterprise == "" {
		return fail("header请求头enterprise参数不能为空!")
	}
	if s.options.External == nil {
		return fail("IAM 集成未配置")
	}
	base, err := s.options.External.BaseData(s.ctx, s.app, enterprise)
	if problem := externalFailure(base, err); problem != nil {
		problem["data"] = []document{}
		return problem
	}
	var records []document
	if !iamRecords(s, base, "default", "default", "", "", &records) {
		return nullFailure("业务")
	}
	return withWrite(s.db.(*sql.DB), s, func(s *request) document {
		previous, err := find(s.ctx, s.db, metadata, document{"sourceParentId": "default", "sourceType": "enterprise"}, false, 0, searchLimit)
		if err != nil {
			return daoFailure("校验", "查找")
		}
		oldID := ""
		for _, record := range previous {
			if text(object(record["sourceObj"])["data"]) == enterprise {
				oldID = text(record["sourceId"])
			}
		}
		response := make([]document, 0, len(records))
		for _, row := range records {
			if err := insert(s.ctx, s.db, metadata, row); err != nil {
				return daoFailure("业务", "更新")
			}
			response = append(response, document{"id": row["sourceId"], "name": row["sourceName"]})
		}
		if oldID != "" {
			if problem := restoreManualMetadata(s, enterprise, oldID); problem != nil {
				return problem
			}
		}
		return withData(response)
	})
}

func iamRecords(s *request, node document, parent string, parentCode any, grand string, grandCode any, out *[]document) bool {
	var code document
	for _, attr := range array(node["ext_attributes"]) {
		if value := object(attr); value != nil && text(value["attr_name"]) == "code" {
			code = value
			break
		}
	}
	if code == nil {
		return false
	}
	id := uuid()
	row := normalized(document{"sourceId": id, "sourceParentId": parent, "sourceParentCode": parentCode,
		"sourceGrandId": grand, "sourceGrandCode": grandCode, "sourceName": node["display_name_cn"], "sourceObj": document{"data": code["value_en"]},
		"sourceType": node["module_name"], "isShare": "yes", "isUsed": "yes", "appId": s.app,
		"createBy": s.actor, "lastUpdateBy": s.actor, "createDate": s.now, "lastUpdateDate": s.now})
	*out = append(*out, row)
	for _, item := range array(node["child_node"]) {
		if obj := object(item); obj != nil && !iamRecords(s, obj, id, code["value_en"], parent, parentCode, out) {
			return false
		}
	}
	return true
}

func restoreManualMetadata(s *request, enterprise, oldID string) document {
	var rows []document
	if problem := collectManual(s, oldID, map[string]bool{}, &rows); problem != nil {
		return problem
	}
	if result := deleteMetaTree(s, oldID, map[string]bool{}); result["code"] != "200" {
		return result
	}
	for _, row := range rows {
		typ := text(row["sourceType"])
		if typ != "account" && typ != "region" && typ != "security_domain" {
			continue
		}
		key := document{"sourceObj.data": object(row["sourceObj"])["data"], "sourceParentCode": row["sourceParentCode"]}
		if typ != "account" {
			key["sourceGrandCode"] = row["sourceGrandCode"]
		}
		matches, err := find(s.ctx, s.db, metadata, key, false, 0, searchLimit)
		if err != nil {
			return daoFailure("业务", "查找")
		}
		if len(matches) == 0 {
			parent := document{"sourceObj.data": row["sourceParentCode"]}
			if typ != "account" {
				parent["sourceParentCode"] = row["sourceGrandCode"]
			}
			if typ == "security_domain" {
				parent["sourceGrandCode"] = enterprise
			}
			parents, err := find(s.ctx, s.db, metadata, parent, false, 0, searchLimit)
			if err != nil {
				return daoFailure("业务", "查找")
			}
			if len(parents) == 0 {
				continue
			}
			row["sourceParentId"], row["sourceParentCode"] = parents[0]["sourceId"], object(parents[0]["sourceObj"])["data"]
			if typ != "account" {
				row["sourceGrandId"], row["sourceGrandCode"] = parents[0]["sourceParentId"], parents[0]["sourceParentCode"]
			}
		}
		if err := insert(s.ctx, s.db, metadata, row); err != nil {
			return daoFailure("业务", "更新")
		}
	}
	return nil
}

func collectManual(s *request, id string, seen map[string]bool, out *[]document) document {
	if id == "" || seen[id] {
		return nil
	}
	seen[id] = true
	records, err := find(s.ctx, s.db, metadata, document{"sourceParentId": id}, false, 0, searchLimit)
	if err != nil {
		return daoFailure("业务", "查找")
	}
	for _, row := range records {
		if text(row["type"]) == "0" {
			*out = append(*out, row)
		}
		if problem := collectManual(s, text(row["sourceId"]), seen, out); problem != nil {
			return problem
		}
	}
	return nil
}
