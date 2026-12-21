package saltjob

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"hiops/internal/node/salt"
)

// ManagedFileJob is the public projection. The upstream identifier, proof,
// credentials and raw upstream responses stay on the server.
type ManagedFileJob struct {
	JobID       string              `json:"jobId" label:"分发作业编号" required:"true"`
	EnvID       string              `json:"envId" label:"环境编号" required:"true"`
	Source      string              `json:"source" label:"来源文件" required:"true"`
	Destination string              `json:"destination" label:"目标路径" required:"true"`
	Backup      bool                `json:"backup" label:"先备份" required:"true"`
	Status      string              `json:"status" label:"作业状态" enum:"pending,succeeded,failed,unknown" required:"true"`
	CreatedAt   time.Time           `json:"createdAt" label:"发起时间" required:"true"`
	Items       []ManagedFileResult `json:"items" label:"逐机结果" required:"true"`
}

type ManagedFileResult struct {
	AssetID        string `json:"assetId" label:"主机资产编号" required:"true"`
	HostName       string `json:"hostName" label:"主机名" required:"true"`
	HostIP         string `json:"hostIp" label:"主机地址" required:"true"`
	MasterID       int64  `json:"masterId" label:"主控编号" required:"true"`
	MinionID       string `json:"minionId" label:"Minion 标识" required:"true"`
	BindingVersion string `json:"bindingVersion" label:"归属修订" required:"true"`
	MasterRevision int64  `json:"masterRevision" label:"主控修订" required:"true"`
	RuleVersion    string `json:"ruleVersion" label:"文件规则修订" required:"true"`
	SHA256         string `json:"sha256" label:"登记摘要" required:"true"`
	State          string `json:"state" label:"分发状态" enum:"ready,submitting,accepted,checking,succeeded,failed,unknown" required:"true"`
	BackupStatus   string `json:"backupStatus" label:"备份状态" enum:"skipped,pending,succeeded,failed,unknown" required:"true"`
	BackupPath     string `json:"backupPath,omitempty" label:"备份路径"`
	BackupSHA256   string `json:"backupSha256,omitempty" label:"原文件摘要"`
	Reason         string `json:"reason,omitempty" label:"原因"`
}

// Query the accepted versions, not a replacement rule. Revalidate every
// target's current authority before returning any of the observations.
func ReadManagedJob(ctx context.Context, tx *sql.Tx, control, env, app, id string) (ManagedFileJob, error) {
	out := ManagedFileJob{JobID: id, EnvID: env, Status: "succeeded"}
	rows, err := tx.QueryContext(ctx, `SELECT j.source,j.destination,j.managed_backup,j.created_at,
 t.asset_id,t.host_name,t.host_ip,t.master_id,t.minion_id,t.grant_id::text,t.master_revision,t.rule_version::text,
 t.sha256,t.state,t.reason,coalesce(t.backup_path,''),coalesce(b.state,''),coalesce(b.source_sha256,'')
 FROM node_salt_file_jobs j JOIN node_salt_file_targets t ON t.job=j.id
 LEFT JOIN node_salt_file_backups b ON (b.app_id,b.asset_id,b.version_path,b.original_path,b.grant_id,b.master_revision,b.rule_version,b.actor)
  =(j.app_id,t.asset_id,t.backup_path,j.destination,t.grant_id,t.master_revision,t.rule_version,j.actor)
 WHERE j.app_id=$1 AND j.id=$2 AND j.managed_backup IS NOT NULL ORDER BY t.ordinal`, app, id)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var t ManagedFileResult
		if err = rows.Scan(&out.Source, &out.Destination, &out.Backup, &out.CreatedAt, &t.AssetID, &t.HostName, &t.HostIP, &t.MasterID, &t.MinionID,
			&t.BindingVersion, &t.MasterRevision, &t.RuleVersion, &t.SHA256, &t.State, &t.Reason, &t.BackupPath, &t.BackupStatus, &t.BackupSHA256); err != nil {
			return out, err
		}
		switch t.State {
		case "succeeded":
		case "failed":
			if out.Status == "succeeded" {
				out.Status = "failed"
			}
		case "unknown":
			if out.Status != "pending" {
				out.Status = "unknown"
			}
		default:
			out.Status = "pending"
		}
		if !out.Backup {
			t.BackupStatus = "skipped"
		} else if t.BackupStatus == "copying" || t.BackupStatus == "" {
			switch t.State {
			case "failed", "unknown", "succeeded":
				if t.State == "failed" && t.BackupStatus == "" {
					t.BackupStatus = "failed"
				} else {
					t.BackupStatus = "unknown"
				}
			default:
				t.BackupStatus = "pending"
			}
		}
		out.Items = append(out.Items, t)
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	if len(out.Items) == 0 {
		return out, sql.ErrNoRows
	}
	for _, t := range out.Items {
		active, err := salt.SaltTargets(ctx, tx, control, env, app, t.HostName)
		if err != nil && !errors.Is(err, salt.ErrSaltTargetAmbiguous) {
			return out, err
		}
		if len(active) != 1 || active[0].AssetID != t.AssetID || active[0].Grant != t.BindingVersion || active[0].Master.ID != t.MasterID ||
			active[0].Master.Revision != t.MasterRevision || active[0].Minion != t.MinionID || active[0].IP != t.HostIP || active[0].Name != t.HostName {
			return out, managedBlocked
		}
		if err = checkManagedChannel(ctx, tx, env, app, t.AssetID); err != nil {
			return out, err
		}
	}
	return out, nil
}
