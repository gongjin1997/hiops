package collect

import (
	"context"
	"database/sql"
	"hiops/internal/cmdb/catalog"
	"log"
	"net/http"
	"strings"
	"time"
)

// SaltHostObservation holds read-only inventory collected from an online
// registered Salt 3008.6 Minion outside any CMDB mutation transaction.
type SaltHostObservation struct {
	AssetID     string
	HostName    string
	HostIP      string
	MinionID    string
	MasterID    int64
	MasterIP    string
	Online      bool
	OSInfo      string
	Uname       string
	Arch        string
	CPU         int
	MemoryBytes int64
	DiskGB      int64
}

// HostSaltScanner probes and reads inventory for hosts bound to registered
// Salt 3008.6 Masters in the specified authorized environment and application.
// All Salt network I/O runs strictly outside CMDB database transactions.
type HostSaltScanner func(ctx context.Context, project, app, actor string, names []string) ([]SaltHostObservation, error)

func applySaltHostObservation(ctx context.Context, tx *sql.Tx, project, app, actor string, observation SaltHostObservation, exactAsset bool) (bool, error) {
	if !observation.Online || observation.HostName == "" || observation.HostIP == "" {
		return false, nil
	}
	var nativeExists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM node_agents
 WHERE project_id=$1 AND disabled_at IS NULL AND (lower(name)=lower($2) OR address=$3))`, project, observation.HostName, observation.HostIP).Scan(&nativeExists); err != nil {
		return false, err
	}
	if nativeExists {
		return false, nil
	}
	p := catalog.Where(catalog.HostKind)
	p.Match("appid", app)
	p.Match("host_name", observation.HostName)
	p.Match("host_innerip", observation.HostIP)
	host, err := catalog.First(ctx, tx, p)
	if err != nil || host == nil {
		return false, err
	}
	if exactAsset && observation.AssetID != "" && host.Str("id") != observation.AssetID {
		return false, nil
	}
	host["status"], host["agent"], host["agent_status"] = true, true, "true"
	if observation.OSInfo != "" {
		host["os_info"] = observation.OSInfo
	}
	if observation.Uname != "" {
		host["uname"] = observation.Uname
	} else if observation.Arch != "" {
		host["uname"] = observation.Arch
	}
	if observation.CPU > 0 {
		host["cpu"] = observation.CPU
	}
	if observation.MemoryBytes > 0 {
		host["memory_size"] = observation.MemoryBytes
	}
	if observation.DiskGB > 0 {
		host["disk_size"] = observation.DiskGB
	}
	catalog.AssetChanges(host, actor, false)
	if err := catalog.Persist(ctx, tx, catalog.HostKind, host, true); err != nil {
		return false, err
	}
	return true, nil
}

func uniqueHostNames(names []string) []string {
	out := make([]string, 0, len(names))
	seen := make(map[string]bool, len(names))
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n != "" && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

func (s service) RefreshSaltHosts(r *http.Request, names []string) int {
	if s.SaltScanner == nil {
		return 0
	}
	unique := uniqueHostNames(names)
	project, app, actor := r.PathValue("project"), catalog.RequestApp(r), r.Header.Get("userid")
	if len(unique) == 0 || project == "" || app == "" || actor == "" {
		return 0
	}
	scanCtx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	observations, err := s.SaltScanner(scanCtx, project, app, actor, unique)
	if err != nil || len(observations) == 0 {
		return 0
	}
	updated := 0
	_, err = catalog.AssetWriteDB(s.DB, r.WithContext(scanCtx), func(ctx context.Context, tx *sql.Tx, app, actor string) (catalog.Result, error) {
		for _, observation := range observations {
			ok, err := applySaltHostObservation(ctx, tx, project, app, actor, observation, true)
			if err != nil {
				return catalog.Result{}, err
			}
			if ok {
				updated++
			}
		}
		return catalog.Success(nil), nil
	})
	if err != nil {
		log.Print("CMDB Salt 资产扫描结果未写入")
		return 0
	}
	return updated
}

func (s service) RefreshTransferredSaltHosts(r *http.Request, sourceProject, sourceApp string, batch TransferredAssetBatch) {
	if s.SaltScanner == nil || s.TransferTarget == nil || len(batch.Hosts) == 0 {
		return
	}
	actor := r.Header.Get("userid")
	if actor == "" {
		return
	}
	names := make([]string, 0, len(batch.Hosts))
	byIdentity := make(map[[2]string]bool, len(batch.Hosts))
	for _, h := range batch.Hosts {
		name, ip := h.Str("host_name"), h.Str("host_innerip")
		if name != "" && ip != "" {
			names = append(names, name)
			byIdentity[[2]string{name, ip}] = true
		}
	}
	unique := uniqueHostNames(names)
	if len(unique) == 0 {
		return
	}
	scanCtx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	// First check any Salt binding in the destination environment; if none exist
	// (typical for newly copied rows), probe read-only Salt inventory from the
	// source environment where the caller is also authorized.
	observations, err := s.SaltScanner(scanCtx, batch.TargetProject, batch.App, actor, unique)
	if err != nil || len(observations) == 0 {
		observations, err = s.SaltScanner(scanCtx, sourceProject, sourceApp, actor, unique)
		if err != nil || len(observations) == 0 {
			return
		}
	}
	filtered := make([]SaltHostObservation, 0, len(observations))
	for _, observation := range observations {
		if observation.Online && byIdentity[[2]string{observation.HostName, observation.HostIP}] {
			filtered = append(filtered, observation)
		}
	}
	if len(filtered) == 0 {
		return
	}
	if err := s.TransferTarget(scanCtx, r.WithContext(scanCtx), batch.Destination, func(tx *sql.Tx, targetProject, app string) error {
		if app != batch.App {
			return catalog.Invalid("目标应用发生变化")
		}
		if err := catalog.CatalogLock(scanCtx, tx, app); err != nil {
			return err
		}
		for _, observation := range filtered {
			if _, err := applySaltHostObservation(scanCtx, tx, targetProject, app, actor, observation, false); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		log.Print("CMDB 转移目标资产的 Salt 扫描结果未写入")
	}
}
