package cmdb

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/lib/pq"
)

// HostTransferTarget supplies an authorized database transaction for one
// destination. The platform owns authorization and database environment binding.
type HostTransferTarget func(context.Context, *http.Request, string, func(*sql.Tx, string, string) error) error

func (s service) transferHosts(w http.ResponseWriter, r *http.Request) {
	var in struct {
		AppIDs []string `json:"appids"`
		Hosts  []struct {
			Name    string `json:"hostName"`
			Address string `json:"hostInnerip"`
		} `json:"hosts"`
	}
	if err := decodeJSON(w, r, &in); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if len(in.AppIDs) == 0 || len(in.AppIDs) > 32 || len(in.Hosts) == 0 || len(in.Hosts) > 1000 {
		writeJSON(w, r, failure(invalid("主机或目标应用列表无效")))
		return
	}
	if s.transferTarget == nil {
		writeJSON(w, r, failure(invalid("未配置目标环境授权")))
		return
	}
	sourceApp := requestApp(r)
	if sourceApp == "" || !hasText(r.Header.Get("userid")) {
		writeJSON(w, r, failure(invalid("缺少当前应用或已认证用户")))
		return
	}
	ctx := r.Context()
	hosts := make([]doc, 0, len(in.Hosts))
	for _, candidate := range in.Hosts {
		candidate.Name, candidate.Address = strings.TrimSpace(candidate.Name), strings.TrimSpace(candidate.Address)
		if !hasText(candidate.Name) || !hasText(candidate.Address) {
			writeJSON(w, r, failure(invalid("转移需要登记主机名和内网地址")))
			return
		}
		p := where(hostKind)
		p.match("appid", sourceApp)
		p.match("host_name", candidate.Name)
		p.match("host_innerip", candidate.Address)
		host, err := first(ctx, s.db, p)
		if err != nil {
			writeJSON(w, r, failure(err))
			return
		}
		if host == nil {
			writeJSON(w, r, failure(invalid("当前应用内未找到主机: "+candidate.Name)))
			return
		}
		hosts = append(hosts, doc{"host_name": host["host_name"], "host_innerip": host["host_innerip"]})
	}
	var problems []string
	var perceptionBatches, saltBatches []transferredAssetBatch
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
		var saved []doc
		var targetEnv, targetApp string
		err := s.transferTarget(ctx, r, requested, func(tx *sql.Tx, targetProject, app string) error {
			targetEnv, targetApp = targetProject, app
			if err := catalogLock(ctx, tx, targetApp); err != nil {
				return err
			}
			if err := lockTransferredNodes(ctx, tx, targetProject, hosts); err != nil {
				return err
			}
			names := make([]string, 0, len(hosts))
			for i, host := range hosts {
				copy := doc{"host_name": host["host_name"], "host_innerip": host["host_innerip"]}
				row, err := saveManagedHostWithSource(ctx, tx, targetProject, targetApp, actor, copy, FieldSourceImported)
				if err == nil {
					saved = append(saved, row)
					names = append(names, host.str("host_name"))
					continue
				}
				if !IsBusinessError(err) {
					return err
				}
				duplicates = append(duplicates, fmt.Sprintf("第%d行 %s: %s", i+1, host.str("host_name"), err))
			}
			if len(names) != 0 {
				_, err := refreshAssetHosts(ctx, tx, targetProject, targetApp, actor, names)
				return err
			}
			return nil
		})
		if err != nil {
			problems = append(problems, requested+": 目标环境拒绝转移或写入失败")
		} else {
			if len(saved) > 0 {
				batch := transferredAssetBatch{requested, targetEnv, targetApp, saved}
				if s.hostIntelligence != nil {
					perceptionBatches = append(perceptionBatches, batch)
				}
				if s.saltScanner != nil {
					saltBatches = append(saltBatches, batch)
				}
			}
			if len(duplicates) > 0 {
				problems = append(problems, requested+": "+strings.Join(duplicates, ", "))
			}
		}
	}
	if len(perceptionBatches) > 0 {
		providerCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		for _, batch := range perceptionBatches {
			if providerCtx.Err() != nil {
				break
			}
			s.refreshTransferredHostPerception(r.WithContext(providerCtx), batch)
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
			s.refreshTransferredSaltHosts(r.WithContext(saltCtx), sourceProject, sourceApp, batch)
		}
	}
	if len(problems) > 0 {
		writeJSON(w, r, failure(invalid(strings.Join(problems, "\n"))))
		return
	}
	writeJSON(w, r, success(nil))
}

// A heartbeat and a transfer serialize on the registered node. Whichever
// commits second can see both durable records and apply the observation.
func lockTransferredNodes(ctx context.Context, tx *sql.Tx, project string, hosts []doc) error {
	names, addresses := make([]string, 0, len(hosts)), make([]string, 0, len(hosts))
	for _, host := range hosts {
		names = append(names, host.str("host_name"))
		addresses = append(addresses, host.str("host_innerip"))
	}
	_, err := tx.ExecContext(ctx, `SELECT id FROM nodes n
WHERE n.project_id=$1 AND n.disabled_at IS NULL AND EXISTS
 (SELECT 1 FROM unnest($2::text[],$3::text[]) AS host(name,address)
 WHERE n.name=host.name AND n.address=host.address)
ORDER BY n.id FOR SHARE OF n`, project, pq.Array(names), pq.Array(addresses))
	return err
}

type transferredAssetBatch struct {
	destination, targetProject, app string
	hosts                           []doc
}

// Optional host inventory probe follows HostService.save. It uses the authorized
// destination and the rows just committed by this request.
func (s service) refreshTransferredHostPerception(r *http.Request, batch transferredAssetBatch) {
	ctx, actor := r.Context(), r.Header.Get("userid")
	var hosts []doc
	if err := s.transferTarget(ctx, r, batch.destination, func(tx *sql.Tx, _, app string) error {
		if app != batch.app {
			return invalid("目标应用发生变化")
		}
		for _, previous := range batch.hosts {
			current, err := hostRecord(ctx, tx, app, previous.str("id"))
			if err != nil {
				return err
			}
			if current != nil && current.str("host_name") == previous.str("host_name") &&
				current.str("host_innerip") == previous.str("host_innerip") {
				hosts = append(hosts, current)
			}
		}
		return nil
	}); err != nil {
		return
	}
	names := make([]string, 0, len(hosts))
	observations := make(map[string]perceivedAssetHost, len(hosts))
	for _, host := range hosts {
		observation, err := s.lookupHostPerception(ctx, batch.app, actor, host)
		if err != nil {
			log.Print("CMDB 转移目标资产的感知结果未确认")
			return
		}
		if observation.data != nil {
			name := host.str("host_name")
			names = append(names, name)
			observations[name] = observation
		}
	}
	if len(observations) == 0 {
		return
	}
	if err := s.transferTarget(ctx, r, batch.destination, func(tx *sql.Tx, _, app string) error {
		if app != batch.app {
			return invalid("目标应用发生变化")
		}
		if err := catalogLock(ctx, tx, app); err != nil {
			return err
		}
		_, err := writeHostPerception(ctx, tx, app, actor, names, observations, false)
		return err
	}); err != nil {
		log.Print("CMDB 转移目标资产的感知结果未写入")
	}
}
