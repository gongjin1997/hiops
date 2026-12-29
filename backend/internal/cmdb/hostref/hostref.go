// Package hostref 规定其他模块怎么从主机台账里认主机，执行、部署、交付都用这里的条件。
//
// 主机退役或删除后，名称和地址可以给新机器用，所以按名称认主机时只看在用的。
// 主机和执行节点怎么对应只看 node_agents.host_asset_id，不比名称和地址。
package hostref

// InUse 是“这是一台在用主机”的条件：没删除，没退役。alias 是 cmdb_hosts 在语句里的别名。
func InUse(alias string) string {
	return `(` + alias + `.lifecycle<>'retired' AND ` + alias + `.deleted_at IS NULL)`
}

// NodeRetired 是“这个执行节点已退役”的条件，alias 是 node_agents 的别名。
func NodeRetired(alias string) string { return alias + `.retired_at IS NOT NULL` }

// NodeForHost 按环境 $1 和主机 h 的编号查询已接入的节点。退役主机保留最后一条关联。
// 显式排除空关联，数据库才能按主机编号使用局部索引。
const NodeForHost = `SELECT id,disabled_at,last_seen,retired_at,token_hash FROM node_agents
 WHERE environment_id=$1 AND host_asset_id<>'' AND host_asset_id=h.id AND token_hash<>'' AND (retired_at IS NULL OR h.lifecycle='retired')
  ORDER BY retired_at DESC NULLS FIRST,id LIMIT 1`
