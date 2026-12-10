package collect

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/lib/pq"
	"hiops/internal/agentproto"
)

type assetScanTarget struct {
	host     doc
	node     string
	snapshot agentproto.InventorySnapshot
}

func assetScanTargets(ctx context.Context, tx *sql.Tx, project, app string, names []string) ([]assetScanTarget, error) {
	if project == "" {
		return nil, invalid("缺少当前环境")
	}
	rows, err := tx.QueryContext(ctx, `SELECT h.payload,n.id,i.payload->'snapshot'
 FROM legacy_cmdb_documents h JOIN legacy_cmdb_documents i ON i.kind=$1 AND i.payload->>'appid'=$2
 JOIN nodes n ON n.id=i.id AND n.project_id=$3 AND n.disabled_at IS NULL
 WHERE h.kind=$4 AND h.payload->>'appid'=$2
   AND (coalesce(cardinality($5::text[]),0)=0 OR h.payload->>'host_name'=ANY($5::text[]))
   AND n.name=h.payload->>'host_name' AND n.address=h.payload->>'host_innerip'
   AND NOT EXISTS (SELECT 1 FROM nodes other WHERE other.id<>n.id AND other.project_id=n.project_id
        AND other.disabled_at IS NULL AND other.name=n.name AND other.address=n.address)
   AND i.payload->>'registeredName'=n.name AND coalesce(i.payload->>'registeredAddress','')=coalesce(n.address,'')
   AND (i.payload->>'observedAt')::timestamptz >= now() - interval '5 minutes'
 ORDER BY h.id,n.id LIMIT 10001 FOR SHARE OF n`, nodeAssetInventory, app, project, hostKind, pq.Array(names))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var targets []assetScanTarget
	var previous string
	for rows.Next() {
		var host, inventory []byte
		var node string
		if err := rows.Scan(&host, &node, &inventory); err != nil {
			return nil, err
		}
		var destination doc
		if err := json.Unmarshal(host, &destination); err != nil {
			return nil, err
		}
		if destination.Str("id") == previous {
			return nil, invalid("主机匹配到多个已登记节点")
		}
		previous = destination.Str("id")
		var snapshot agentproto.InventorySnapshot
		if err := json.Unmarshal(inventory, &snapshot); err != nil {
			return nil, err
		}
		targets = append(targets, assetScanTarget{destination, node, snapshot})
	}
	if len(targets) > 10000 {
		return nil, invalid("单次资产复扫的目标过多")
	}
	return targets, rows.Err()
}

func applyHostSnapshot(ctx context.Context, tx *sql.Tx, project string, target assetScanTarget, actor string) error {
	host := target.host
	now := time.Now().UTC()
	host["status"], host["agent"], host["agent_status"] = true, true, "true"
	MergeCollectedHostFields(host, collectedHostFieldsFromSnapshot(target.snapshot), now)
	if _, _, _, err := ApplyRegionRulesToHostTx(ctx, tx, project, host, now); err != nil {
		return err
	}
	assetChanges(host, actor, false)
	return persist(ctx, tx, hostKind, host, true)
}

func setObservedRelation(ctx context.Context, tx *sql.Tx, kind, app, key, value, name string, data doc) error {
	match := where(kind)
	match.Match("appid", app)
	match.Match(key, value)
	match.Match("host_name", name)
	old, err := first(ctx, tx, match)
	if err != nil {
		return err
	}
	id := ""
	if old != nil {
		id = old.Str("id")
		if data == nil && old.Str("node_id") != "" {
			return remove(ctx, tx, kind, id)
		}
	}
	if data == nil {
		return nil
	}
	if id == "" {
		id = newID(true)
	}
	data["id"], data["appid"], data[key], data["host_name"] = id, app, value, name
	return persist(ctx, tx, kind, data, false)
}

func assetScanList(raw string) []string {
	items := []string{}
	seen := map[string]bool{}
	for _, item := range strings.Split(raw, ",") {
		item = strings.TrimSpace(item)
		if item != "" && !seen[item] {
			seen[item] = true
			items = append(items, item)
		}
	}
	return items
}

// refreshAssetHosts writes only observations available for the named hosts.
func refreshAssetHosts(ctx context.Context, tx *sql.Tx, project, app, actor string, names []string) (int, error) {
	targets, err := assetScanTargets(ctx, tx, project, app, names)
	if err != nil {
		return 0, err
	}
	for _, target := range targets {
		if err := applyHostSnapshot(ctx, tx, project, target, actor); err != nil {
			return 0, err
		}
	}
	return len(targets), nil
}

func (s service) rescanHosts(w http.ResponseWriter, r *http.Request) {
	var names []string
	if err := decodeJSON(w, r, &names); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if len(names) == 0 || len(names) > 1000 {
		writeJSON(w, r, failure(invalid("主机列表不能为空或过长")))
		return
	}
	var nativeCount int
	out, err := assetWrite(s, r, func(ctx context.Context, tx *sql.Tx, app, actor string) (result, error) {
		count, err := refreshAssetHosts(ctx, tx, r.PathValue("project"), app, actor, names)
		if err != nil {
			return result{}, err
		}
		nativeCount = count
		if count == 0 {
			return result{}, invalid("没有当前环境已登记节点的近期资产上报")
		}
		return success(nil), nil
	})
	if err != nil {
		if nativeCount == 0 && s.SaltScanner != nil && IsBusinessError(err) {
			if saltCount := s.refreshSaltHosts(r, names); saltCount > 0 {
				out = success(nil)
				err = nil
			}
		}
		if err != nil {
			out = failure(err)
		}
	} else if nativeCount < len(names) && s.SaltScanner != nil {
		s.refreshSaltHosts(r, names)
	}
	writeJSON(w, r, out)
}

type processScanRequest struct {
	ID        string `json:"id"`
	HostNames string `json:"hostNames"`
}

func processScanInputs(w http.ResponseWriter, r *http.Request) ([]processScanRequest, error) {
	switch r.Method {
	case http.MethodGet:
		return []processScanRequest{{r.URL.Query().Get("ids"), r.URL.Query().Get("host_names")}}, nil
	default:
		var input []processScanRequest
		if err := decodeJSON(w, r, &input); err != nil {
			return nil, err
		}
		if len(input) > 1000 {
			return nil, invalid("业务进程扫描条目过多")
		}
		return input, nil
	}
}

func (s service) rescanProcesses(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodHead {
		writeJSON(w, r, success(nil))
		return
	}
	input, err := processScanInputs(w, r)
	if err != nil {
		writeJSON(w, r, failure(invalid("进程扫描格式无效")))
		return
	}
	out, err := assetWrite(s, r, func(ctx context.Context, tx *sql.Tx, app, actor string) (result, error) {
		for _, request := range input {
			processIDs, names := assetScanList(request.ID), assetScanList(request.HostNames)
			if len(processIDs) == 0 || len(names) == 0 {
				if r.Method == http.MethodGet {
					return result{}, invalid("进程id和主机名不能为空")
				}
				continue
			}
			targets, err := assetScanTargets(ctx, tx, r.PathValue("project"), app, names)
			if err != nil {
				return result{}, err
			}
			if len(targets) == 0 {
				return result{}, invalid("没有当前环境已登记节点的近期资产上报")
			}
			p := where(processCatalog)
			p.Match("appid", app)
			p.Add("(id=ANY(?::text[]) OR payload->>'process_id'=ANY(?::text[]))", pq.Array(processIDs))
			definitions, err := many(ctx, tx, p, "seq", searchLimit, 0)
			if err != nil {
				return result{}, err
			}
			for _, target := range targets {
				if target.snapshot.Processes == nil {
					continue
				}
				processes := map[string]bool{}
				for _, name := range target.snapshot.Processes {
					processes[name] = true
				}
				for _, definition := range definitions {
					processID := definition.Str("process_id")
					if processID == "" {
						continue
					}
					rule := definition.Str("process_rule")
					name := target.host.Str("host_name")
					var observation doc
					if processes[rule] || processes[definition.Str("name")] {
						observation = doc{"name": definition["name"], "process_rule": rule, "node_id": target.node, "observed_at": stamp()}
						assetChanges(observation, actor, true)
					}
					if err := setObservedRelation(ctx, tx, hostProcessCatalog, app, "process_id", processID, name, observation); err != nil {
						return result{}, err
					}
				}
			}
		}
		return success(nil), nil
	})
	if err != nil {
		out = failure(err)
	}
	writeJSON(w, r, out)
}

func (s service) rescanHostAccounts(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodHead {
		writeJSON(w, r, success(nil))
		return
	}
	request := r.URL.Query()
	out, err := assetWrite(s, r, func(ctx context.Context, tx *sql.Tx, app, actor string) (result, error) {
		if requested := request.Get("appid"); requested == "" || requested != app {
			return result{}, invalid("required params appid can't be null or outside the environment.")
		}
		targets, err := assetScanTargets(ctx, tx, r.PathValue("project"), app, []string{})
		if err != nil {
			return result{}, err
		}
		if len(targets) == 0 {
			return result{}, invalid("没有当前环境已登记节点的近期资产上报")
		}
		p := where(systemUser)
		p.Match("appid", app)
		if ids := assetScanList(request.Get("ids")); len(ids) > 0 {
			p.Add("payload->>'system_user_oid'=ANY(?::text[])", pq.Array(ids))
		}
		accounts, err := many(ctx, tx, p, "seq", searchLimit, 0)
		if err != nil {
			return result{}, err
		}
		for _, target := range targets {
			present := map[string]agentproto.HostAccount{}
			for _, account := range target.snapshot.Accounts {
				present[account.Name] = account
			}
			for _, account := range accounts {
				name, id := account.Str("name"), account.Str("system_user_oid")
				if id == "" {
					continue
				}
				local, exists := present[name]
				if !exists {
					continue
				}
				link := doc{"name": name, "uid": local.UID, "gid": local.GID, "home_dir": local.Home, "node_id": target.node, "observed_at": stamp()}
				assetChanges(link, actor, true)
				if err := setObservedRelation(ctx, tx, systemUserHost, app, "system_user_oid", id, target.host.Str("host_name"), link); err != nil {
					return result{}, fmt.Errorf("store observed account relation: %w", err)
				}
			}
		}
		return success(nil), nil
	})
	if err != nil {
		out = failure(err)
	}
	writeJSON(w, r, out)
}
