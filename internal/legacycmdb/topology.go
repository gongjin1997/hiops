package legacycmdb

import (
	"context"
	"database/sql"
	"fmt"
)

func deleteTopologyNode(ctx context.Context, tx *sql.Tx, model doc) error {
	app := model.str("appid")
	p := where(topology)
	p.match("appId", app)
	p.match("objId", model.str("uniqueId"))
	node, err := first(ctx, tx, p)
	if err != nil || node == nil {
		return err
	}
	for _, edge := range []struct{ id, name, targetID, targetName string }{
		{"preObjId", "preObjName", "nextObjId", "nextObjName"},
		{"nextObjId", "nextObjName", "preObjId", "preObjName"},
	} {
		other := where(topology)
		other.match("appId", app)
		other.match("objId", node.str(edge.id))
		neighbor, err := first(ctx, tx, other)
		if err != nil {
			return err
		}
		if neighbor == nil {
			return invalid("invalid params, BusinessModel is not exists.")
		}
		neighbor[edge.targetID], neighbor[edge.targetName] = node[edge.targetID], node[edge.targetName]
		if err = persist(ctx, tx, topology, neighbor, true); err != nil {
			return err
		}
	}
	if err = remove(ctx, tx, topology, node.str("id")); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM legacy_cmdb_documents WHERE kind=$1 AND payload->>'appId'=$2 AND payload->>'asstType'='bk_mainline'", associations, app); err != nil {
		return err
	}
	active := where(topology)
	active.match("appId", app)
	nodes, err := many(ctx, tx, active, "seq", 9999, 0)
	if err != nil {
		return err
	}
	if len(nodes) == 0 {
		active.args[len(active.args)-1] = systemApp
		nodes, err = many(ctx, tx, active, "seq", 9999, 0)
		if err != nil {
			return err
		}
	}
	for _, item := range nodes {
		src, dst := item.str("objId"), item.str("preObjId")
		if src == "m_biz" {
			continue
		}
		edge := doc{"id": newID(false), "appId": item["appId"], "srcModel": src, "destModel": dst, "mapping": "1:1",
			"asstType": "bk_mainline", "uniqueId": fmt.Sprintf("%s_bk_mainline_%s", src, dst), "edit": true}
		if err = checkAssociation(ctx, tx, edge, -1); err != nil {
			return err
		}
		now := stamp()
		edge["createdDate"], edge["lastUpdatedDate"] = now, now
		if err = persist(ctx, tx, associations, edge, true); err != nil {
			return err
		}
		if err = addCoordinates(ctx, tx, item.str("appId"), src); err != nil {
			return err
		}
		if err = addCoordinates(ctx, tx, item.str("appId"), dst); err != nil {
			return err
		}
	}
	return nil
}
