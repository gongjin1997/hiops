package legacyconfigcenter

import "strings"

func monitorView(s *request) document {
	op := strings.ToLower(text(s.body["optType"]))
	id, name := text(s.body["mvId"]), text(s.body["mvName"])
	body := object(s.body["mvBody"])
	switch op {
	case "query":
		criteria := document{"appId": s.defaultApp(), "mvId": id}
		rows, err := find(s.ctx, s.db, views, criteria, false, 0, searchLimit)
		if err != nil {
			return daoFailure("业务", "查找")
		}
		out := make([]document, 0, len(rows))
		for _, row := range rows {
			if name != "" && row["mvName"] == nil {
				return nullFailure("业务")
			}
			if strings.Contains(text(row["mvName"]), name) {
				out = append(out, entity(views, row))
			}
		}
		return withData(out)
	case "delete":
		ids := array(s.body["mvIds"])
		if len(ids) == 0 {
			return fail("mvIds不能为空!")
		}
		for _, value := range ids {
			target := text(value)
			if target == "" {
				return fail("mvIds不能为空!")
			}
			if _, err := s.db.ExecContext(s.ctx, `DELETE FROM legacy_config_center_docs WHERE kind=$1 AND (id=$2 OR payload->>'mvId'=$2 OR payload->>'id'=$2)`, views.index, target); err != nil {
				return daoFailure("业务", "删除")
			}
		}
		return success()
	case "add", "update":
		if op == "update" && id == "" {
			return fail("mvId不能为空!")
		}
		if name == "" {
			return fail("mvName不能为空!")
		}
		if body == nil {
			return fail("mvBody不能为空且取值为JSON对象!")
		}
		row := document{"mvName": name, "mvBody": body, "appId": s.defaultApp(), "lasterUpdateBy": s.actor, "lasterUpdateDate": s.now}
		if op == "add" {
			row["mvId"], row["createdBy"], row["createdDate"] = uuid(), s.actor, s.now
			if err := insert(s.ctx, s.db, views, row); err != nil {
				return daoFailure("业务", "更新")
			}
		} else if err := patch(s.ctx, s.db, views, id, row); err != nil {
			return daoFailure("业务", "更新")
		}
		return success()
	default:
		return fail("optType取值错误!")
	}
}
