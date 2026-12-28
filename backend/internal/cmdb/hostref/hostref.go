// Package hostref 规定其他模块怎么从主机台账里认主机，执行、部署、交付都用这里的条件。
//
// 主机退役或删除后，名称和地址可以给新机器用，所以按名称认主机时只看在用的。
// 主机和执行节点怎么对应只看 node_agents.host_asset_id，不比名称和地址。
package hostref

// InUse 是“这是一台在用主机”的条件：没删除，没退役。alias 是 cmdb_hosts 在语句里的别名。
func InUse(alias string) string {
	return `(` + alias + `.lifecycle<>'retired' AND ` + alias + `.deleted_at IS NULL)`
}

// OnlyRetired 是“叫这个名称的主机全都退役了”的条件。name、address 是语句里的表达式，
// address 为空串时只按名称找；台账里没有这台主机时不算退役。
func OnlyRetired(name, address string) string {
	return `(SELECT coalesce(bool_and(h.lifecycle='retired'),false) FROM cmdb_hosts h WHERE h.deleted_at IS NULL
 AND h.name=` + name + ` AND (` + address + `='' OR h.address=` + address + `))`
}

// NodeRetired 是“这个执行节点已退役”的条件，alias 是 node_agents 的别名。
func NodeRetired(alias string) string { return alias + `.retired_at IS NOT NULL` }
