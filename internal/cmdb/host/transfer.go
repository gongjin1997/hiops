package host

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/lib/pq"
	"hiops/internal/cmdb/catalog"
	"hiops/internal/cmdb/collect"
)

func (s service) TransferHosts(w http.ResponseWriter, r *http.Request) {
	var in struct {
		AppIDs []string `json:"appids"`
		Hosts  []struct {
			Name    string `json:"hostName"`
			Address string `json:"hostInnerip"`
		} `json:"hosts"`
	}
	if err := catalog.DecodeJSON(w, r, &in); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if len(in.AppIDs) == 0 || len(in.AppIDs) > 32 || len(in.Hosts) == 0 || len(in.Hosts) > 1000 {
		catalog.WriteJSON(w, r, catalog.Failure(catalog.Invalid("主机或目标应用列表无效")))
		return
	}
	if s.TransferTarget == nil {
		catalog.WriteJSON(w, r, catalog.Failure(catalog.Invalid("未配置目标环境授权")))
		return
	}
	sourceApp := catalog.RequestApp(r)
	if sourceApp == "" || !catalog.HasText(r.Header.Get("userid")) {
		catalog.WriteJSON(w, r, catalog.Failure(catalog.Invalid("缺少当前应用或已认证用户")))
		return
	}
	ctx := r.Context()
	hosts := make([]catalog.Doc, 0, len(in.Hosts))
	for _, candidate := range in.Hosts {
		candidate.Name, candidate.Address = strings.TrimSpace(candidate.Name), strings.TrimSpace(candidate.Address)
		if !catalog.HasText(candidate.Name) || !catalog.HasText(candidate.Address) {
			catalog.WriteJSON(w, r, catalog.Failure(catalog.Invalid("转移需要登记主机名和内网地址")))
			return
		}
		p := catalog.Where(catalog.HostKind)
		p.Match("appid", sourceApp)
		p.Match("host_name", candidate.Name)
		p.Match("host_innerip", candidate.Address)
		host, err := catalog.First(ctx, s.DB, p)
		if err != nil {
			catalog.WriteJSON(w, r, catalog.Failure(err))
			return
		}
		if host == nil {
			catalog.WriteJSON(w, r, catalog.Failure(catalog.Invalid("当前应用内未找到主机: "+candidate.Name)))
			return
		}
		hosts = append(hosts, catalog.Doc{"host_name": host["host_name"], "host_innerip": host["host_innerip"]})
	}
	var problems []string
	var saltBatches []collect.TransferredAssetBatch
	seen := map[string]bool{}
	actor := r.Header.Get("userid")
	for _, requested := range in.AppIDs {
		requested = strings.TrimSpace(requested)
		if requested == "" {
			problems = append(problems, "目标应用不能为空")
			continue
		}
		if seen[requested] {
			continue
		}
		seen[requested] = true
		var duplicates []string
		var saved []catalog.Doc
		var targetEnv, targetApp string
		err := s.TransferTarget(ctx, r, requested, func(tx *sql.Tx, targetProject, app string) error {
			targetEnv, targetApp = targetProject, app
			if err := catalog.CatalogLock(ctx, tx, targetApp); err != nil {
				return err
			}
			if err := lockTransferredNodes(ctx, tx, targetProject, hosts); err != nil {
				return err
			}
			names := make([]string, 0, len(hosts))
			for i, host := range hosts {
				copy := catalog.Doc{"host_name": host["host_name"], "host_innerip": host["host_innerip"]}
				row, err := SaveManagedHostWithSource(ctx, tx, targetProject, targetApp, actor, copy, catalog.FieldSourceImported)
				if err == nil {
					saved = append(saved, row)
					names = append(names, host.Str("host_name"))
					continue
				}
				msg, ok := catalog.BusinessErrorMessage(err)
				if !ok {
					return err
				}
				duplicates = append(duplicates, fmt.Sprintf("第%d行 %s: %s", i+1, host.Str("host_name"), msg))
			}
			if len(names) != 0 {
				_, err := collect.RefreshAssetHosts(ctx, tx, targetProject, targetApp, actor, names)
				return err
			}
			return nil
		})
		if err != nil {
			problems = append(problems, requested+": 目标环境拒绝转移或写入失败")
		} else {
			if len(saved) > 0 && s.Collector.SaltScanner != nil {
				saltBatches = append(saltBatches, collect.TransferredAssetBatch{Destination: requested, TargetProject: targetEnv, App: targetApp, Hosts: saved})
			}
			if len(duplicates) > 0 {
				problems = append(problems, requested+": "+strings.Join(duplicates, ", "))
			}
		}
	}
	if len(saltBatches) > 0 {
		saltCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		sourceProject := r.PathValue("project")
		for _, batch := range saltBatches {
			if saltCtx.Err() != nil {
				break
			}
			s.Collector.RefreshTransferredSaltHosts(r.WithContext(saltCtx), sourceProject, sourceApp, batch)
		}
	}
	if len(problems) > 0 {
		catalog.WriteJSON(w, r, catalog.Failure(catalog.Invalid(strings.Join(problems, "\n"))))
		return
	}
	catalog.WriteJSON(w, r, catalog.Success(nil))
}

// A heartbeat and a transfer serialize on the registered node. Whichever
// commits second can see both durable records and apply the observation.
func lockTransferredNodes(ctx context.Context, tx *sql.Tx, project string, hosts []catalog.Doc) error {
	names, addresses := make([]string, 0, len(hosts)), make([]string, 0, len(hosts))
	for _, host := range hosts {
		names = append(names, host.Str("host_name"))
		addresses = append(addresses, host.Str("host_innerip"))
	}
	_, err := tx.ExecContext(ctx, `SELECT id FROM node_agents n
WHERE n.project_id=$1 AND n.disabled_at IS NULL AND EXISTS
 (SELECT 1 FROM unnest($2::text[],$3::text[]) AS host(name,address)
 WHERE n.name=host.name AND n.address=host.address)
ORDER BY n.id FOR SHARE OF n`, project, pq.Array(names), pq.Array(addresses))
	return err
}
