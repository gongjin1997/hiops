package configcenter

import (
	"fmt"
	"sort"
	"strings"

	"github.com/lib/pq"
)

func metadataRoutes() []route {
	return []route{
		{"POST", MetadataPrefix + "/query", "", false, queryMetadata},
		{"POST", MetadataPrefix + "/query2", "", false, queryMetadata2},
		{"POST", MetadataPrefix + "/save", "", true, saveMetadata},
		{"POST", MetadataPrefix + "/delete", "", true, deleteMetadata},
		{"POST", MetadataPrefix + "/update", "", true, updateMetadata},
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
	ids, codes, problem := collectMetaSubtree(s, id, map[string]bool{})
	if problem != nil {
		return problem
	}
	if len(ids) > 0 {
		refs, err := findMetadataReferences(s, ids, codes)
		if err != nil {
			return daoFailure("业务", "查找")
		}
		if len(refs) > 0 {
			return fail("基础数据节点已被引用，无法删除：" + strings.Join(refs, "；"))
		}
	}
	return deleteMetaTree(s, id, map[string]bool{})
}

func collectMetaSubtree(s *request, id string, seen map[string]bool) ([]string, []string, document) {
	if id == "" || seen[id] {
		return nil, nil, nil
	}
	seen[id] = true
	row, err := get(s.ctx, s.db, metadata, id)
	if err != nil {
		return nil, nil, daoFailure("业务", "查找")
	}
	ids := []string{id}
	codes := []string{}
	if row != nil {
		if obj := object(row["sourceObj"]); obj != nil {
			if code := strings.TrimSpace(text(obj["data"])); code != "" {
				codes = append(codes, code)
			}
		}
	}
	children, err := find(s.ctx, s.db, metadata, document{"sourceParentId": id}, false, 0, searchLimit)
	if err != nil {
		return nil, nil, daoFailure("业务", "查找")
	}
	for _, child := range children {
		cIDs, cCodes, prob := collectMetaSubtree(s, text(child["sourceId"]), seen)
		if prob != nil {
			return nil, nil, prob
		}
		ids = append(ids, cIDs...)
		codes = append(codes, cCodes...)
	}
	return ids, codes, nil
}

func findMetadataReferences(s *request, sourceIDs, codes []string) ([]string, error) {
	refs := []string{}
	matchValues := make([]string, 0, len(sourceIDs)+len(codes))
	seenVal := map[string]bool{}
	for _, v := range append(append([]string(nil), sourceIDs...), codes...) {
		v = strings.TrimSpace(v)
		if v != "" && !seenVal[v] {
			seenVal[v] = true
			matchValues = append(matchValues, v)
		}
	}
	// 1. Check CMDB hosts referencing any node in the subtree.
	var cmdbExists bool
	if err := s.db.QueryRowContext(s.ctx, `SELECT to_regclass('legacy_cmdb_documents') IS NOT NULL`).Scan(&cmdbExists); err != nil {
		return nil, err
	}
	if cmdbExists {
		rows, err := s.db.QueryContext(s.ctx, `SELECT coalesce(payload->>'host_name', id), coalesce(payload->>'host_innerip', '')
 FROM legacy_cmdb_documents
 WHERE kind='cmdb_host_t'
   AND (
     payload->>'group_id' = ANY($1::text[])
     OR payload->>'enterprise_id' = ANY($1::text[])
     OR payload->>'region_id' = ANY($1::text[])
     OR payload->>'security_area_id' = ANY($1::text[])
     OR payload->>'security_area' = ANY($1::text[])
     OR (coalesce(payload->>'region_id','')='' AND payload->>'region_code' = ANY($2::text[]))
     OR (coalesce(payload->>'security_area_id','')='' AND payload->>'security_area_code' = ANY($2::text[]))
   )
 ORDER BY id LIMIT 20`, pq.Array(sourceIDs), pq.Array(matchValues))
		if err != nil {
			return nil, err
		}
		var hostLabels []string
		for rows.Next() {
			var name, ip string
			if err = rows.Scan(&name, &ip); err != nil {
				rows.Close()
				return nil, err
			}
			if ip != "" {
				hostLabels = append(hostLabels, fmt.Sprintf("%s(%s)", name, ip))
			} else {
				hostLabels = append(hostLabels, name)
			}
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
		if len(hostLabels) > 0 {
			refs = append(refs, "主机["+strings.Join(hostLabels, ", ")+"]")
		}
	}
	// 2. Check region rules referencing any node in the subtree.
	var ruleTable sqlNullString
	if err := s.db.QueryRowContext(s.ctx, `SELECT coalesce(to_regclass('cmdb_region_rules')::text, to_regclass('public.cmdb_region_rules')::text, '')`).Scan(&ruleTable); err != nil {
		return nil, err
	}
	if ruleTable.Valid && ruleTable.String != "" {
		q := `SELECT id, name FROM ` + ruleTable.String + ` WHERE (target_region = ANY($1::text[]) OR target_security_zone = ANY($1::text[]))`
		args := []any{pq.Array(matchValues)}
		if s.options.ProjectID != "" {
			q += ` AND project_id = $2`
			args = append(args, s.options.ProjectID)
		}
		q += ` ORDER BY id LIMIT 20`
		rows, err := s.db.QueryContext(s.ctx, q, args...)
		if err != nil {
			return nil, err
		}
		var ruleLabels []string
		for rows.Next() {
			var rid, rname string
			if err = rows.Scan(&rid, &rname); err != nil {
				rows.Close()
				return nil, err
			}
			if rname != "" {
				ruleLabels = append(ruleLabels, fmt.Sprintf("%s(%s)", rname, rid))
			} else {
				ruleLabels = append(ruleLabels, rid)
			}
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
		if len(ruleLabels) > 0 {
			refs = append(refs, "区域规则["+strings.Join(ruleLabels, ", ")+"]")
		}
	}
	return refs, nil
}

type sqlNullString struct {
	String string
	Valid  bool
}

func (ns *sqlNullString) Scan(value any) error {
	if value == nil {
		ns.String, ns.Valid = "", false
		return nil
	}
	switch v := value.(type) {
	case string:
		ns.String, ns.Valid = v, true
	case []byte:
		ns.String, ns.Valid = string(v), true
	default:
		ns.String, ns.Valid = fmt.Sprint(v), true
	}
	return nil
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
