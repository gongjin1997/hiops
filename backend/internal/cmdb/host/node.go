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

	"github.com/lib/pq"

	"hiops/internal/agentproto"
	"hiops/internal/cmdb/region"
)

const linkAgents = `UPDATE node_agents n SET host_asset_id=h.id FROM cmdb_hosts h
 WHERE n.environment_id=$1 AND n.host_asset_id='' AND n.retired_at IS NULL AND n.token_hash<>'' AND ($2='' OR n.id=$2) AND ($3::text[] IS NULL OR h.id=ANY($3))
 AND h.name=n.name AND h.address=n.address AND h.lifecycle<>'retired' AND h.deleted_at IS NULL
 AND NOT EXISTS(SELECT 1 FROM node_agents o WHERE o.environment_id=$1 AND o.host_asset_id=h.id AND o.retired_at IS NULL)`

// Link 把还没对上主机的节点连到名称和地址都一样的在用主机，一台主机只连一个，之后只认
// node_agents.host_asset_id。主机登记、改名、恢复，节点接入、上报时调用；node、host 留空是不限。
// 还没领到凭据的节点不连：它还没有接入。
func Link(ctx context.Context, tx *sql.Tx, env, node string, hosts ...string) error {
	if node == "" && len(hosts) == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, linkAgents, env, node, pq.Array(hosts))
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
	// 节点行已由上报事务锁住。已关联且摘要相同时，一次查询只更新采集时间。
	var host string
	var same bool
	err = tx.QueryRowContext(ctx, `WITH agent AS (
 SELECT id,host_asset_id FROM node_agents WHERE id=$1 AND environment_id=$2
 ), refreshed AS (
 UPDATE node_reports r SET observed_at=clock_timestamp() FROM agent a
 WHERE r.node_id=a.id AND r.digest=$3 RETURNING 1
 )
 SELECT host_asset_id, EXISTS(SELECT 1 FROM refreshed) FROM agent`, node, env, digest).Scan(&host, &same)
	if err != nil {
		return err
	}
	if host == "" {
		err = tx.QueryRowContext(ctx, linkAgents+` RETURNING n.host_asset_id`, env, node, nil).Scan(&host)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	} else if same {
		return nil
	}
	if !same {
		// 直接用计算摘要时的 JSON 读取数组。未上报的列表存为空数组。
		result, err := tx.ExecContext(ctx, `INSERT INTO node_reports(node_id,observed_at,digest,os,arch,cpu_count,memory_bytes,disk_bytes,disks,interfaces,processes,managed_files)
 SELECT $1,clock_timestamp(),$2,$3,$4,$5,$6,$7,coalesce(doc->'disks','[]'),coalesce(doc->'interfaces','[]'),
 coalesce(doc->'processes','[]'),coalesce(doc->'managedFiles','[]') FROM (SELECT $8::jsonb AS doc) snapshot
 ON CONFLICT (node_id) DO UPDATE SET observed_at=excluded.observed_at,digest=excluded.digest,
 os=excluded.os,arch=excluded.arch,cpu_count=excluded.cpu_count,memory_bytes=excluded.memory_bytes,disk_bytes=excluded.disk_bytes,
 disks=excluded.disks,interfaces=excluded.interfaces,processes=excluded.processes,managed_files=excluded.managed_files`,
			node, digest, in.OS, in.Arch, in.CPUCount, in.MemoryBytes, in.DiskBytes, raw)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil {
			return err
		} else if n != 1 {
			return errors.New("节点采集结果未写入")
		}
	}
	if host == "" {
		return nil
	}
	return region.Apply(ctx, tx, env, true, host)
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
