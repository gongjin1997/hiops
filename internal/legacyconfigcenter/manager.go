package legacyconfigcenter

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var labelPattern = regexp.MustCompile(`^[\x{4e00}-\x{9fa5}a-zA-Z0-9_]+$`)
var keyPattern = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]*$`)

func addLabelConfig(s *request) document {
	body := s.body
	if body["attribute"] == nil {
		return nullFailure("初始化")
	}
	name := text(body["labelName"])
	attr := strings.NewReplacer("key=", "key:", "value=", "value:").Replace(text(body["attribute"]))
	suppliedID := text(body["confId"])
	id := suppliedID
	add := id == ""
	item := document{"labelName": name, "attribute": attr,
		"lastUpdatedBy": s.actor, "lastUpdatedDate": s.now}
	if add {
		id = uuid()
		item["appId"], item["appName"], item["createdBy"], item["createdDate"] = s.app, s.appName, s.actor, s.now
	}
	item["confId"] = id
	switch {
	case name == "":
		return fail("请求参数labelName不能为空!")
	case utf16Len(name) > 50 || !labelPattern.MatchString(name):
		return fail("请求参数labelName且不能超过50个字符、只能由中文、英文、数字组成")
	case attr != "" && (utf16Len(attr) > 50 || !labelPattern.MatchString(attr)):
		return fail("请求参数attribute且不能超过50个字符、只能由中文、英文、数字组成")
	}
	same, err := find(s.ctx, s.db, labels, document{"labelName": name}, false, 0, searchLimit)
	if err != nil {
		return daoFailure("校验", "查找")
	}
	var duplicate document
	if len(same) > 1 || len(same) == 1 && text(same[0]["confId"]) != id {
		duplicate = fail("标签名" + name + "已经存在!")
	}
	if !add {
		current, err := get(s.ctx, s.db, labels, id)
		if err != nil {
			return daoFailure("校验", "查找")
		}
		if current == nil {
			add = true
			item["appId"], item["appName"], item["createdBy"], item["createdDate"] = body["appId"], body["appname"], s.actor, s.now
		} else {
			if current["appId"] == nil {
				return nullFailure("校验")
			}
			if text(current["appId"]) != s.ownerApp {
				return fail("无修改此标签的权限: " + javaText(current["labelName"]))
			}
		}
	}
	if duplicate != nil {
		return duplicate
	}
	params := array(body["configs"])
	pending, problem := prepareParams(s, params, id, add)
	if problem != nil {
		return problem
	}
	// The released service writes parameter additions, then updates, then the label.
	for _, param := range pending.add {
		if err := insert(s.ctx, s.db, configs, param); err != nil {
			return daoFailure("业务", "保存")
		}
	}
	for _, param := range pending.update {
		pid := text(param["paramsId"])
		delete(param, "paramsId")
		if err := patch(s.ctx, s.db, configs, pid, param); err != nil {
			return daoFailure("业务", "更新")
		}
	}
	if add {
		if err := insert(s.ctx, s.db, labels, normalized(item)); err != nil {
			return daoFailure("after", "保存")
		}
	} else {
		delete(item, "confId")
		if err := patch(s.ctx, s.db, labels, id, item); err != nil {
			return daoFailure("after", "更新")
		}
	}
	return success()
}

type paramBatch struct{ add, update []document }

func prepareParams(s *request, params []any, id string, add bool) (paramBatch, document) {
	var batch paramBatch
	if len(params) == 0 {
		return batch, nil
	}
	existing, err := find(s.ctx, s.db, configs, document{"confId": id}, false, 0, searchLimit)
	if err != nil {
		return batch, daoFailure("校验", "查找")
	}
	oldKeys := make(map[string]string, len(existing))
	for _, row := range existing {
		oldKeys[text(row["key"])] = text(row["paramsId"])
	}
	all := make([]document, 0, len(params))
	for i, input := range params {
		row := object(input)
		if row == nil {
			return batch, nullFailure("校验")
		}
		if problem := validateParam(row, i); problem != "" {
			return batch, fail(problem)
		}
		all = append(all, row)
	}
	seen := map[string]bool{}
	for i, row := range all {
		k := text(row["key"])
		if seen[k] {
			return batch, fail(fmt.Sprintf("传入参数configs[%d]数据对象存在重复的key取值!", i))
		}
		seen[k] = true
	}
	for i, row := range all {
		if old, exists := oldKeys[text(row["key"])]; exists && old != text(row["paramsId"]) {
			return batch, fail(fmt.Sprintf("传入参数configs[%d].key的取值已经在数据库中存在!", i))
		}
	}
	for _, row := range all {
		k, typ := text(row["key"]), text(row["type"])
		value := any(text(row["value"]))
		if obj := object(row["value"]); obj != nil {
			value = string(compact(obj))
		} else if values := array(row["value"]); values != nil {
			value = string(compact(values))
		}
		if typ == "pwd" {
			value = encryptPassword(text(value), s.options.WorkKey)
			if value == nil {
				return batch, fail("配置中心工作密钥未设置或无效，密码参数未保存")
			}
		}
		record := document{"key": k, "type": typ, "value": value, "name": text(row["name"]), "desc": stringField(row["desc"]),
			"lastUpdatedBy": s.actor, "lastUpdatedDate": s.now}
		pid := text(row["paramsId"])
		if add || pid == "" {
			record["paramsId"], record["confId"], record["createdBy"], record["createdDate"] = uuid(), id, s.actor, s.now
			batch.add = append(batch.add, normalized(record))
		} else {
			record["paramsId"] = pid
			batch.update = append(batch.update, record)
		}
	}
	return batch, nil
}

func validateParam(row document, i int) string {
	prefix := fmt.Sprintf("传入参数configs[%d]", i)
	name, k, typ, value := text(row["name"]), text(row["key"]), strings.ToLower(text(row["type"])), text(row["value"])
	switch {
	case value == "":
		return prefix + ".value参数不能为空!"
	case strings.Contains(value, "{{") || strings.Contains(value, "{%") || strings.Contains(value, "{#"):
		return prefix + ".value参数不能包含“{{“， “ {%”，“{#”"
	case name == "" || k == "" || typ == "":
		return prefix + ".name/key/type参数不能为空!"
	case strings.Contains(name, "/") || utf16Len(name) > 128:
		return prefix + ".name不能超过128个字符，且不能含有“/”字符"
	case typ != "string" && typ != "json" && typ != "hosts" && typ != "pwd":
		return prefix + ".type参数取值不存在!"
	case !keyPattern.MatchString(k):
		return prefix + ".key参数取值格式不正确!(必须字母开头,可以带数字和下划线)"
	}
	switch typ {
	case "json":
		if object(row["value"]) == nil {
			return prefix + ".value格式必须是JSON类型!"
		}
	case "hosts":
		values := array(row["value"])
		if len(values) == 0 {
			return prefix + ".value格式必须是List列表对象类型,且不能为空!"
		}
		for j, v := range values {
			host := object(v)
			sub := fmt.Sprintf("%s.value[%d]", prefix, j)
			if host == nil {
				return sub + "格式必须是JSON类型!"
			}
			if text(host["hostName"]) == "" || text(host["ip"]) == "" {
				return sub + ".hostName/ip取值不能为空!"
			}
		}
	}
	return ""
}

func queryConfigs(s *request) document {
	op := text(s.body["operationType"])
	mode := strings.ToLower(op)
	if op == "" {
		return fail("请求参数operationType不能为空!")
	}
	if mode != "labels" && mode != "configs" && mode != "all" {
		return fail("请求参数operationType取值错误!(labels: 查询标签列表, configs: 查询标签下配置,all: 查询标签和标签下的所有数据)")
	}
	id := text(s.body["confId"])
	ids := array(s.body["confIds"])
	if mode == "configs" && id == "" && len(ids) == 0 {
		return fail("operationType取值configs时confId/confIds不能为空!")
	}
	page := newPage(s.body)
	filter := document{"confId": id}
	if len(ids) > 0 {
		filter["confId"] = ids
	}
	rows, err := find(s.ctx, s.db, labels, filter, false, 0, searchLimit)
	if err != nil {
		return daoFailure("业务", "查找")
	}
	labelName, labelName1, attr := text(s.body["labelName"]), s.body["labelName1"], s.body["attribute"]
	app := ""
	activeAppFilter := false
	if f := s.body["filterByAppid"]; f != nil && !strings.EqualFold(text(f), "false") {
		app = firstValue(s.headers["ops-appid"], s.headers["x-user-appid"])
		activeAppFilter = app != ""
	}
	selected := make([]document, 0, len(rows))
	for _, label := range rows {
		label = entity(labels, label)
		name := label["labelName"]
		if (labelName != "" || labelName1 != nil) && name == nil {
			return nullFailure("业务")
		}
		if !strings.Contains(text(name), labelName) || !strings.Contains(text(name), text(labelName1)) {
			continue
		}
		if activeAppFilter && label["appId"] == nil {
			return nullFailure("业务")
		}
		if activeAppFilter && text(label["appId"]) != app {
			continue
		}
		if attr != nil && label["attribute"] == nil {
			return nullFailure("业务")
		}
		if attr != nil && !strings.Contains(text(label["attribute"]), text(attr)) {
			continue
		}
		if mode != "labels" {
			values, problem := queryParams(s, label, op == "configs", page)
			if problem != nil {
				return problem
			}
			label["configs"] = values
		}
		selected = append(selected, label)
	}
	result := withData(selected)
	if page != nil {
		result["data"] = page.slice(selected)
		result["pageInfo"] = page
	}
	return result
}

func queryParams(s *request, label document, canPage bool, page *paging) ([]document, document) {
	offset, size := 0, searchLimit
	paged := canPage && page != nil
	if paged {
		offset = max(int(page.RowStart), 0)
		size = min(int(page.PageSize), searchLimit)
		if offset+size > 10000 {
			return nil, daoFailure("业务", "查找")
		}
	}
	rows, err := find(s.ctx, s.db, configs, document{"confId": label["confId"]}, paged, offset, size)
	if err != nil {
		return nil, daoFailure("业务", "查找")
	}
	name, key := text(s.body["name"]), text(s.body["key"])
	selected := make([]document, 0, len(rows))
	for _, record := range rows {
		if text(record["type"]) == "pwd" && strings.HasPrefix(text(record["value"]), encryptedPrefix) {
			value := decryptPassword(text(record["value"]), s.options.WorkKey)
			if value == nil {
				delete(record, "value")
			} else {
				record["value"] = value
			}
		}
		if name != "" && record["name"] == nil {
			return nil, nullFailure("业务")
		}
		if !strings.Contains(text(record["name"]), name) {
			continue
		}
		if key != "" && record["key"] == nil {
			return nil, nullFailure("业务")
		}
		if strings.Contains(text(record["key"]), key) {
			selected = append(selected, entity(configs, record))
		}
	}
	return selected, nil
}

type paging struct {
	PageNum    int32 `json:"pageNum"`
	PageSize   int32 `json:"pageSize"`
	StartIndex int64 `json:"startIndex"`
	EndIndex   int32 `json:"endIndex"`
	RowStart   int32 `json:"rowStart"`
	RowCount   int   `json:"rowCount"`
	Total      int   `json:"total"`
	TotalPages int   `json:"totalPages"`
	Flag       bool  `json:"flag"`
}

func newPage(body document) *paging {
	number, size := number(body["pageNum"]), number(body["pageSize"])
	if number < 1 || size < 1 {
		return nil
	}
	return &paging{PageNum: number, PageSize: size, RowStart: (number - 1) * size, StartIndex: (int64(number)-1)*int64(size) + 1, EndIndex: number * size, Flag: true}
}
func number(raw any) int32 {
	if truth, ok := raw.(bool); ok {
		if truth {
			return 1
		}
		return 0
	}
	val, err := strconv.ParseInt(strings.ReplaceAll(text(raw), ",", ""), 10, 32)
	if err != nil {
		if _, ok := raw.(string); !ok {
			if f, err := strconv.ParseFloat(text(raw), 64); err == nil {
				return int32(f)
			}
		}
		return 0
	}
	return int32(val)
}
func (p *paging) slice(data []document) []document {
	p.Total, p.RowCount = len(data), len(data)
	if len(data) == 0 {
		return data
	}
	size := int(p.PageSize)
	p.TotalPages = (len(data)-1)/size + 1
	page := min(int(p.PageNum), p.TotalPages)
	start := (page - 1) * size
	return data[start:min(start+size, len(data))]
}

func addGroup(s *request) document {
	id, name, kind := text(s.body["groupId"]), text(s.body["groupName"]), text(s.body["type"])
	attr := array(s.body["attribute"])
	switch {
	case kind != "api" && kind != "config":
		return fail("type类型不能为空且仅能为api或config！")
	case name == "" || utf16Len(name) > 12:
		return fail("groupName不能为空且长度不能大于12！")
	case len(attr) == 0:
		return fail("attribute不能为空！")
	}
	fields := map[string]bool{"url": true, "appid": true, "method": true, "desc": true, "createBy": true, "labelName1": true, "appId": true, "attribute": true}
	for _, value := range attr {
		row := object(value)
		if row == nil {
			return nullFailure("校验")
		}
		if !fields[text(row["key"])] {
			return fail("attribute.key is not valid！")
		}
	}
	row := document{"groupName": name, "attribute": attr, "appId": s.app, "type": kind, "lastUpdatedBy": s.actor, "lastUpdatedDate": s.now}
	if id == "" {
		rows, err := find(s.ctx, s.db, groups, document{"appId": s.app, "type": kind, "groupName": name}, false, 0, searchLimit)
		if err != nil {
			return daoFailure("校验", "查找")
		}
		if len(rows) > 0 {
			return fail("groupName已经存在")
		}
		row["groupId"], row["createdBy"], row["createdDate"] = uuid(), s.actor, s.now
		if err := insert(s.ctx, s.db, groups, row); err != nil {
			return daoFailure("业务", "更新")
		}
	} else if err := patch(s.ctx, s.db, groups, id, row); err != nil {
		return daoFailure("业务", "更新")
	}
	return success()
}

func queryGroups(s *request) document {
	typ := text(s.body["type"])
	if typ == "" {
		return fail("请求参数type不能为空！")
	}
	rows, err := find(s.ctx, s.db, groups, document{"appId": s.app, "type": typ}, false, 0, searchLimit)
	if err != nil {
		return daoFailure("业务", "查找")
	}
	name := text(s.body["groupName"])
	out := make([]document, 0, len(rows))
	for _, row := range rows {
		if name != "" && row["groupName"] == nil {
			return nullFailure("业务")
		}
		if strings.Contains(text(row["groupName"]), name) {
			out = append(out, entity(groups, row))
		}
	}
	return document{"code": "200", "group": out}
}

func deleteGroup(s *request) document {
	id := text(s.body["groupId"])
	if id == "" {
		return fail("请求参数groupId不能为空!")
	}
	if err := remove(s.ctx, s.db, groups, document{"groupId": id}); err != nil {
		return daoFailure("业务", "删除")
	}
	return success()
}

func deleteConfigs(s *request) document {
	labelIDs, configIDs := array(s.body["labelIds"]), array(s.body["configIds"])
	if len(labelIDs) == 0 && len(configIDs) == 0 {
		return fail("请求参数labelIds和configIds不能为同时为空!")
	}
	if labelIDs == nil {
		return nullFailure("业务")
	}
	outcome := success()
	for _, id := range labelIDs {
		value := text(id)
		owned, problem := ownsLabel(s, value)
		if problem != nil {
			return problem
		}
		if !owned {
			outcome = fail("至少一个label未成功删除：未找到label或权限不足")
			continue
		}
		terms := document{"confId": value}
		if err := remove(s.ctx, s.db, labels, terms); err != nil {
			return daoFailure("业务", "删除")
		}
		if err := remove(s.ctx, s.db, configs, terms); err != nil {
			return fail("业务执行失败!ElasticSearch请求异常")
		}
	}
	if configIDs == nil {
		return nullFailure("业务")
	}
	for _, id := range configIDs {
		value := text(id)
		cfg, err := get(s.ctx, s.db, configs, value)
		if err != nil {
			return daoFailure("业务", "查找")
		}
		if cfg == nil {
			outcome = fail("未找到此config: " + javaText(id))
			continue
		}
		owned, problem := ownsLabel(s, text(cfg["confId"]))
		if problem != nil {
			return problem
		}
		if !owned {
			outcome = fail("至少一个config未成功删除：权限不足")
			continue
		}
		if err := remove(s.ctx, s.db, configs, document{"paramsId": value}); err != nil {
			return fail("业务执行失败!ElasticSearch请求异常")
		}
	}
	return outcome
}

func ownsLabel(s *request, id string) (bool, document) {
	if id == "" {
		return false, nil
	}
	label, err := get(s.ctx, s.db, labels, id)
	if err != nil {
		return false, daoFailure("业务", "查找")
	}
	if label == nil {
		return false, nil
	}
	if label["appId"] == nil {
		return false, nullFailure("业务")
	}
	return text(label["appId"]) == s.ownerApp, nil
}

func replaceConfigsByHost(s *request) document {
	id := text(s.body["configID"])
	if id == "" {
		return fail("配置中心参数configID取值不能为空!")
	}
	hosts := object(s.body["hosts"])
	if hosts == nil {
		return fail(`替换的机器对象列表不能为空!格式:{"VM1":{"hostName":"xxxx","ip":"xxx"},"VM2":{...},...}`)
	}
	display, valid := hostDisplay(hosts)
	if !valid {
		return nullFailure("校验")
	}
	rows, err := find(s.ctx, s.db, configs, document{"lId": id}, false, 0, searchLimit)
	if err != nil {
		return daoFailure("校验", "查找")
	}
	if len(rows) == 0 {
		return fail("配置中心标签ID为" + id + "的标签下没有配置参数可以替换机器信息!")
	}
	for i, row := range rows {
		rows[i] = entity(configs, row)
	}
	return renderHostConfigRows(rows, hosts, display)
}

func hostDisplay(hosts document) (map[string]any, bool) {
	display := make(map[string]any, len(hosts)*2)
	for vm, input := range hosts {
		host := object(input)
		if host == nil {
			return nil, false
		}
		display[vm+"_hostName"], display[vm+"_ip"] = host["hostName"], host["ip"]
	}
	return display, true
}

// RenderHostConfigValues applies the same ordered VM substitutions used by
// the config API. The caller owns the rows and the environment selection.
func RenderHostConfigValues(rows []map[string]any, hosts map[string]any) error {
	display, valid := hostDisplay(hosts)
	if !valid {
		return errors.New("主机参数格式无效")
	}
	result := renderHostConfigRows(rows, hosts, display)
	if result["code"] != "200" {
		return errors.New(text(result["msg"]))
	}
	return nil
}

func renderHostConfigRows(rows []document, hosts document, display map[string]any) document {
	names := make([]string, 0, len(display))
	for key := range display {
		names = append(names, key)
	}
	sort.Strings(names)
	for _, row := range rows {
		if row["key"] == nil {
			return nullFailure("业务")
		}
		k, kind, value := text(row["key"]), text(row["type"]), text(row["value"])
		if !strings.HasPrefix(k, "hostType_") {
			if !strings.EqualFold(kind, "hosts") {
				for _, key := range names {
					if row["value"] == nil || display[key] == nil {
						return nullFailure("业务")
					}
					value = strings.ReplaceAll(value, key, text(display[key]))
				}
				row["value"] = value
			}
			continue
		}
		if strings.EqualFold(kind, "string") {
			if row["value"] == nil {
				return nullFailure("业务")
			}
			names := strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == ';' || r == ' ' })
			next := make([]document, 0, len(names))
			for _, vm := range names {
				host := object(hosts[vm])
				if host == nil {
					return document{"code": "201", "msg": "传入的机器信息没有" + vm + "的取值!", "data": rows}
				}
				next = append(next, host)
			}
			row["type"], row["value"] = "hosts", string(compact(next))
		}
	}
	return withData(rows)
}

func updateConfByApp(s *request) document {
	entries := array(s.body["configs"])
	if len(entries) == 0 {
		return fail("configs参数不能为空!")
	}
	list := make([]document, 0, len(entries))
	for i, input := range entries {
		row := object(input)
		if row == nil {
			continue
		}
		for _, name := range []string{"pid", "value"} {
			if text(row[name]) == "" {
				return fail(fmt.Sprintf("configs[%d].%s参数不能为空!", i, name))
			}
		}
		list = append(list, row)
	}
	if err := updateDeploymentConfigValues(s.ctx, s.db, s.options, s.ownerApp, "", list, s.now, false); err != nil {
		var rejected DeploymentConfigRejection
		if errors.As(err, &rejected) {
			return fail(rejected.Error())
		}
		return daoFailure("业务", "更新")
	}
	return success()
}
