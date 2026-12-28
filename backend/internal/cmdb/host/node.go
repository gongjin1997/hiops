package host

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"hiops/internal/agentproto"
	"hiops/internal/cmdb/region"
)

// Link 把还没对上主机的节点连到名称和地址都一样的在用主机，一台主机只连一个，之后只认
// node_agents.host_asset_id。主机登记、改名、恢复，节点接入、上报时调用；node、host 留空是不限。
// 还没领到凭据的节点不连：它还没有接入。
func Link(ctx context.Context, tx *sql.Tx, env, node, host string) error {
	_, err := tx.ExecContext(ctx, `UPDATE node_agents n SET host_asset_id=h.id FROM cmdb_hosts h
 WHERE n.environment_id=$1 AND n.host_asset_id='' AND n.retired_at IS NULL AND n.token_hash<>'' AND ($2='' OR n.id=$2) AND ($3='' OR h.id=$3)
 AND h.name=n.name AND h.address=n.address AND h.lifecycle<>'retired' AND h.deleted_at IS NULL
 AND NOT EXISTS(SELECT 1 FROM node_agents o WHERE o.environment_id=$1 AND o.host_asset_id=h.id AND o.retired_at IS NULL)`, env, node, host)
	return err
}

// retireNode 让主机的节点跟着退役，发布、执行和接入马上认。
func retireNode(ctx context.Context, tx *sql.Tx, env, host string) error {
	_, err := tx.ExecContext(ctx, `UPDATE node_agents SET retired_at=now() WHERE environment_id=$1 AND host_asset_id=$2 AND retired_at IS NULL`, env, host)
	return err
}

// reviveNode 恢复主机最后退役的那个节点。它的名称可能让给过新机器（见接入时的 releaseRetiredNames），
// 现在没人用就还给它。
func reviveNode(ctx context.Context, tx *sql.Tx, env string, host HostAssetView) error {
	_, err := tx.ExecContext(ctx, `UPDATE node_agents SET retired_at=NULL,name=CASE WHEN x.free THEN $3 ELSE name END,address=CASE WHEN x.free THEN $4 ELSE address END
 FROM (SELECT NOT EXISTS(SELECT 1 FROM node_agents WHERE environment_id=$1 AND name=$3) AS free) x
 WHERE id=(SELECT id FROM node_agents WHERE environment_id=$1 AND host_asset_id=$2 AND retired_at IS NOT NULL ORDER BY retired_at DESC,id LIMIT 1)`,
		env, host.ID, host.HostName, host.Address)
	if err != nil {
		return err
	}
	return Link(ctx, tx, env, "", host.ID)
}

// busy 说明主机现在为什么不能退役或删除，空串表示可以。
func busy(ctx context.Context, tx *sql.Tx, env, host string) (reason string, err error) {
	err = tx.QueryRowContext(ctx, `WITH node AS (SELECT id FROM node_agents WHERE environment_id=$1 AND host_asset_id=$2 AND retired_at IS NULL)
 SELECT CASE
 WHEN EXISTS(SELECT 1 FROM cmdb_host_uses WHERE host_id=$2 AND returned_at IS NULL) THEN '还有没归还的使用登记'
 WHEN EXISTS(SELECT 1 FROM release_tasks t JOIN node ON node.id=t.node_id WHERE t.status IN ('queued','running')) THEN '还有没跑完的发布任务'
 WHEN EXISTS(SELECT 1 FROM node_service_operations o JOIN node ON node.id=o.node_id WHERE o.status IN ('queued','leased'))
  OR EXISTS(SELECT 1 FROM node_agent_installs i JOIN node ON node.id=i.node_id WHERE i.status IN ('queued','leased')) THEN '还有没做完的节点操作'
 WHEN EXISTS(SELECT 1 FROM ops_basic_targets o JOIN node ON node.id=o.node_id WHERE o.status IN ('queued','running')) THEN '还有没跑完的运维作业'
 ELSE '' END`, env, host).Scan(&reason)
	return reason, err
}

// ErrInvalidReport 是节点上报的内容不对。
var ErrInvalidReport = errors.New("节点上报的主机信息无效")

// Report 保存节点上报的主机情况。内容有变化，或者刚连上主机时，再按区域规则给主机归一次类：
// 规则也看采集到的网卡地址。
func Report(ctx context.Context, tx *sql.Tx, env, node string, in agentproto.InventorySnapshot) error {
	if !validReport(in) {
		return ErrInvalidReport
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(raw)
	digest := hex.EncodeToString(sum[:])
	var before string
	if err = tx.QueryRowContext(ctx, `SELECT host_asset_id FROM node_agents WHERE id=$1`, node).Scan(&before); err != nil {
		return err
	}
	if err = Link(ctx, tx, env, node, ""); err != nil {
		return err
	}
	var host string
	if err = tx.QueryRowContext(ctx, `SELECT host_asset_id FROM node_agents WHERE id=$1`, node).Scan(&host); err != nil {
		return err
	}
	same, err := tx.ExecContext(ctx, `UPDATE node_reports SET observed_at=clock_timestamp() WHERE node_id=$1 AND digest=$2`, node, digest)
	if err != nil {
		return err
	}
	if n, err := same.RowsAffected(); err != nil || n > 0 && host == before {
		return err
	}
	list := func(v any) string {
		raw, _ := json.Marshal(v)
		if string(raw) == "null" {
			return "[]"
		}
		return string(raw)
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO node_reports(node_id,observed_at,digest,os,arch,cpu_count,memory_bytes,disk_bytes,disks,interfaces,processes,managed_files)
 VALUES($1,clock_timestamp(),$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) ON CONFLICT (node_id) DO UPDATE SET observed_at=excluded.observed_at,digest=excluded.digest,
 os=excluded.os,arch=excluded.arch,cpu_count=excluded.cpu_count,memory_bytes=excluded.memory_bytes,disk_bytes=excluded.disk_bytes,
 disks=excluded.disks,interfaces=excluded.interfaces,processes=excluded.processes,managed_files=excluded.managed_files`,
		node, digest, in.OS, in.Arch, in.CPUCount, in.MemoryBytes, in.DiskBytes, list(in.Disks), list(in.Interfaces), list(in.Processes), list(in.ManagedFiles)); err != nil {
		return err
	}
	if host == "" {
		return nil
	}
	return region.Apply(ctx, tx, env, host)
}

func validReport(in agentproto.InventorySnapshot) bool {
	text := func(value string, limit int) bool {
		return strings.TrimSpace(value) != "" && len(value) <= limit && utf8.ValidString(value) && !strings.ContainsAny(value, "\x00\r\n")
	}
	if !text(in.OS, 32) || !text(in.Arch, 32) || in.CPUCount < 1 || in.CPUCount > 65536 || in.MemoryBytes < 0 || in.DiskBytes < 0 ||
		len(in.Disks) > 256 || len(in.Interfaces) > 128 || len(in.Processes) > agentproto.MaxInventoryEntries || len(in.ManagedFiles) > 128 {
		return false
	}
	for _, d := range in.Disks {
		if !text(d.MountPoint, 512) || d.TotalBytes < 0 || d.FreeBytes < 0 {
			return false
		}
	}
	for _, i := range in.Interfaces {
		if !text(i.Name, 64) || len(i.Addresses) > 64 {
			return false
		}
	}
	for _, process := range in.Processes {
		if !text(process, 256) {
			return false
		}
	}
	seen := map[string]bool{}
	for _, f := range in.ManagedFiles {
		if seen[f.Application] || !text(f.Application, 128) || f.Status != "present" && f.Status != "absent" && f.Status != "unavailable" ||
			f.ArtifactBytes < 0 || f.ConfigurationBytes < 0 || f.Status == "present" && f.ArtifactBytes == 0 {
			return false
		}
		seen[f.Application] = true
	}
	return true
}
