// Package hostref 规定其他模块怎么从主机台账里认主机，执行、部署、交付、Salt 都用这里的条件。
//
// 主机退役或删除后，名称和地址可以给新机器用。所以“有同名的退役主机”说明不了新机器不能用，
// 要看有没有同名的在用主机；查重也只跟在用的主机比。
package hostref

// Retired 是“这条台账已退役”的条件，alias 是 cmdb_instances 在语句里的别名。
func Retired(alias string) string {
	return `(lower(coalesce(` + alias + `.payload->>'lifecycle_status',''))='retired' OR coalesce(` + alias + `.payload->>'retired_at','')<>'')`
}

// InUse 是“这条台账是一台在用主机”的条件：是主机，没删除，没退役。
func InUse(alias string) string {
	return `(` + alias + `.kind='cmdb_host_t' AND NOT ` + Retired(alias) + `)`
}

// OnlyRetired 是“叫这个名称的主机全都退役了”的条件。name、address 是语句里的表达式，
// address 为空串时只按名称找；台账里没有这台主机时不算退役。
func OnlyRetired(name, address string) string {
	return `(SELECT coalesce(bool_and(` + Retired("h") + `),false) FROM cmdb_instances h WHERE h.kind='cmdb_host_t'
 AND h.payload->>'host_name'=` + name + ` AND (` + address + `='' OR h.payload->>'host_innerip'=` + address + `))`
}

// NodeRetired 是“这个执行节点已退役”的条件，alias 是 node_agents 的别名。旧台账单独记过退役，一起认。
func NodeRetired(alias string) string {
	return `(` + alias + `.retired_at IS NOT NULL OR EXISTS(SELECT 1 FROM cmdb_inventory_assets a
 WHERE a.project_id=` + alias + `.project_id AND a.node_id=` + alias + `.id AND a.retired_at IS NOT NULL))`
}
