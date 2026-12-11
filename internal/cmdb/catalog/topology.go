package catalog

import (
	"context"
	"database/sql"
	"fmt"
)

func DeleteTopologyNode(ctx context.Context, tx *sql.Tx, model doc) error {
	app := model.Str("appid")
	p := Where(topology)
	p.Match("appId", app)
	p.Match("objId", model.Str("uniqueId"))
	node, err := First(ctx, tx, p)
	if err != nil || node == nil {
		return err
	}
	for _, edge := range []struct{ id, name, targetID, targetName string }{
		{"preObjId", "preObjName", "nextObjId", "nextObjName"},
		{"nextObjId", "nextObjName", "preObjId", "preObjName"},
	} {
		other := Where(topology)
		other.Match("appId", app)
		other.Match("objId", node.Str(edge.id))
		neighbor, err := First(ctx, tx, other)
		if err != nil {
			return err
		}
		if neighbor == nil {
			return invalid("invalid params, BusinessModel is not exists.")
		}
		neighbor[edge.targetID], neighbor[edge.targetName] = node[edge.targetID], node[edge.targetName]
		if err = Persist(ctx, tx, topology, neighbor, true); err != nil {
			return err
		}
	}
	if err = Remove(ctx, tx, topology, node.Str("id")); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM cmdb_associations WHERE payload->>'appId'=$1 AND payload->>'asstType'='bk_mainline'", app); err != nil {
		return err
	}
	active := Where(topology)
	active.Match("appId", app)
	nodes, err := Many(ctx, tx, active, "seq", 9999, 0)
	if err != nil {
		return err
	}
	if len(nodes) == 0 {
		active.Args[len(active.Args)-1] = systemApp
		nodes, err = Many(ctx, tx, active, "seq", 9999, 0)
		if err != nil {
			return err
		}
	}
	for _, item := range nodes {
		src, dst := item.Str("objId"), item.Str("preObjId")
		if src == "m_biz" {
			continue
		}
		edge := doc{"id": NewID(false), "appId": item["appId"], "srcModel": src, "destModel": dst, "mapping": "1:1",
			"asstType": "bk_mainline", "uniqueId": fmt.Sprintf("%s_bk_mainline_%s", src, dst), "edit": true}
		if err = checkAssociation(ctx, tx, edge, -1); err != nil {
			return err
		}
		now := Stamp()
		edge["createdDate"], edge["lastUpdatedDate"] = now, now
		if err = Persist(ctx, tx, associations, edge, true); err != nil {
			return err
		}
		if err = AddCoordinates(ctx, tx, item.Str("appId"), src); err != nil {
			return err
		}
		if err = AddCoordinates(ctx, tx, item.Str("appId"), dst); err != nil {
			return err
		}
	}
	return nil
}
