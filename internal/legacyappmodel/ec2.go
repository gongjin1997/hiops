package legacyappmodel

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const EC2Prefix = ServicePrefix + "/template"
const EC2TaskPrefix = ServicePrefix + "/ec2Task"
const ec2Family = "dp_ec2template"
const ec2TaskFamily = "dp_ec2task"

func (s service) registerEC2(mux *http.ServeMux, access func(http.Handler) http.Handler) {
	for name, op := range map[string]operation{"save": s.saveEC2, "query": s.queryEC2, "update": s.updateEC2, "delete": s.deleteEC2,
		"queryImages": s.queryResourceImages, "flavorTypes": s.queryFlavorTypes, "flavors": s.queryFlavors} {
		mux.Handle("POST "+EC2Prefix+"/"+name, access(s.handle(op)))
	}
	mux.Handle("POST "+EC2TaskPrefix+"/query", access(s.handle(s.queryEC2Tasks)))
	mux.Handle("POST "+EC2TaskPrefix+"/create", access(s.handle(s.createCloudEC2Task)))
}

func (s service) saveEC2(r *http.Request, in document) (reply, error) {
	return s.writeEC2(r, in, false)
}

func (s service) updateEC2(r *http.Request, in document) (reply, error) {
	return s.writeEC2(r, in, true)
}

func (s service) writeEC2(r *http.Request, in document, update bool) (reply, error) {
	for _, key := range []string{"templateName", "enterprise", "appid", "projectId", "account"} {
		value := in.string(key)
		if strings.TrimSpace(value) == "" || len(value) > 255 {
			return reply{}, modelError("请求参数" + key + "不能为空或超长!")
		}
	}
	name := in.string("templateName")
	if utf8.RuneCountInString(name) < 2 || utf8.RuneCountInString(name) > 32 || !stackGroupName.MatchString(name) {
		return reply{}, modelError("模板名称须为 2 到 32 位汉字、字母、数字、下划线、连字符或点")
	}
	if raw := in["extendParam"]; raw != nil {
		obj, ok := raw.(map[string]any)
		d := document(obj)
		n, _ := strconv.Atoi(d.string("period_num"))
		switch d.string("period_type") {
		case "month":
			ok = ok && n >= 1 && n <= 9
		case "year":
			ok = ok && n >= 1 && n <= 3
		default:
			ok = false
		}
		if !ok {
			return reply{}, modelError("包月类型最多 9 月，包年类型最多 3 年")
		}
	}
	ctx, app, actor := r.Context(), appID(r), r.Header.Get("userid")
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	now := time.Now().Format(timeFormat)
	id := uuid()
	entry := document{"id": id, "createdAppid": app, "createdBy": actor, "createdDate": now}
	if update {
		id = in.string("id")
		if id == "" {
			return reply{}, modelError("请求参数id不能为空!")
		}
		var raw []byte
		err = tx.QueryRowContext(ctx, `SELECT payload FROM liveops_deployment_doc WHERE family=$1 AND id=$2 AND payload->>'createdAppid'=$3`, ec2Family, id, app).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return reply{}, modelError("此id对应的资源申请模板不存在!")
		}
		if err != nil {
			return reply{}, err
		}
		entry, err = decodeDocument(raw)
		if err != nil {
			return reply{}, err
		}
	}
	for _, key := range []string{"templateName", "description", "enterprise", "appid", "userId", "projectId", "account", "accountName",
		"bizType", "region", "regionName", "availabilityZone", "azName", "securityArea", "securityAreaName",
		"flavor", "flavorName", "flavorType", "flavorTypeName", "vcpus", "ram", "cpu", "memory",
		"imageId", "imageName", "imageType", "imageVolumes", "volumes", "number", "alias", "extendParam"} {
		if value, ok := in[key]; ok {
			entry[key] = value
		}
	}
	entry["id"], entry["lastUpdatedDate"], entry["lastUpdatedBy"] = id, now, actor
	if err = saveDocument(ctx, tx, ec2Family, id, entry); err != nil {
		return reply{}, err
	}
	if err = tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "ec2.template.save", id)
	return reply{Code: "200", Data: entry, Message: "success"}, nil
}

func (s service) queryEC2(r *http.Request, in document) (reply, error) {
	return s.queryResourceDocs(r, in, ec2Family, "createdAppid", []string{"enterprise", "appid", "userId"}, "templateName", "")
}

func (s service) queryEC2Tasks(r *http.Request, in document) (reply, error) {
	if id := in.string("id"); validCloudComputeID(id) {
		if err := s.refreshCloudEC2Task(r.Context(), appID(r), id); err != nil {
			return reply{}, err
		}
	}
	return s.queryResourceDocs(r, in, ec2TaskFamily, "appid", []string{"enterprise", "userId", "status"}, "taskName", "keyword")
}

func (s service) queryResourceDocs(r *http.Request, in document, family, owner string, exact []string, partial, nested string) (reply, error) {
	page, size, err := pagination(in)
	if err != nil {
		return reply{}, err
	}
	ownership := `payload->>'` + owner + "'"
	if family == ec2TaskFamily {
		ownership = `coalesce(nullif(payload->>'appId',''),payload->>'appid')`
	}
	query := `SELECT id,payload FROM liveops_deployment_doc WHERE family=$1 AND ` + ownership + `=$2 AND ($3='' OR id=$3)`
	args := []any{family, appID(r), in.string("id")}
	for _, key := range exact {
		if value := in.string(key); value != "" {
			args = append(args, value)
			query += " AND payload->>'" + key + "'=$" + strconv.Itoa(len(args))
		}
	}
	if value := in.string(partial); partial != "" && value != "" {
		args = append(args, value)
		query += " AND strpos(payload->>'" + partial + "',$" + strconv.Itoa(len(args)) + ")>0"
	}
	rows, err := s.db.QueryContext(r.Context(), query+" ORDER BY payload->>'createdDate' DESC NULLS LAST,seq DESC", args...)
	if err != nil {
		return reply{}, err
	}
	data, err := readDocuments(rows, "id")
	if err != nil {
		return reply{}, err
	}
	if raw := in.string(nested); nested != "" && raw != "" {
		keywords := map[string]bool{}
		for _, keyword := range strings.Split(raw, ",") {
			keywords[keyword] = true
		}
		filtered := make([]document, 0)
		for _, item := range data {
			for _, instance := range item.objects("ec2List") {
				if keywords[instance.string("host_name")] || keywords[instance.string("ip_address")] {
					filtered = append(filtered, item)
					break
				}
			}
		}
		data = filtered
	}
	if family == ec2TaskFamily {
		for i, row := range data {
			data[i] = privateOrderMachineAttrs(row)
		}
	}
	out := reply{Code: "200", Data: data}
	if family == ec2Family {
		out.Message = "success"
	}
	if page > 0 {
		total := len(data)
		out.Total = &total
		start, end := min((page-1)*size, int64(total)), min(page*size, int64(total))
		out.Data = data[start:end]
	}
	return out, nil
}

func (s service) deleteEC2(r *http.Request, in document) (reply, error) {
	id := in.string("id")
	if id == "" {
		return reply{}, modelError("请求参数id不能为空!")
	}
	var raw []byte
	err := s.db.QueryRowContext(r.Context(), `DELETE FROM liveops_deployment_doc
WHERE family=$1 AND id=$2 AND payload->>'createdAppid'=$3 RETURNING payload`, ec2Family, id, appID(r)).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return reply{}, modelError("此id对应的申请资源模板不存在!")
	}
	if err != nil {
		return reply{}, err
	}
	doc, err := decodeDocument(raw)
	if err != nil {
		return reply{}, err
	}
	doc["id"] = id
	s.record(r, "ec2.template.delete", id)
	return reply{Code: "200", Data: doc, Message: "删除申请资源模板成功"}, nil
}
