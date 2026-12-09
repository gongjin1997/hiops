package configcenter

import (
	"sort"
	"strings"
)

func metadataRoutes() []route {
	return []route{
		{"POST", MetadataPrefix + "/query", "", false, queryMetadata},
		{"POST", MetadataPrefix + "/query2", "", false, queryMetadata2},
		{"POST", MetadataPrefix + "/save", "", true, saveMetadata},
		{"POST", MetadataPrefix + "/delete", "", true, deleteMetadata},
		{"POST", MetadataPrefix + "/update", "", true, updateMetadata},
		{"POST", MetadataPrefix + "/pushCmdb", "", false, pushCMDB},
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
