package host

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"hiops/internal/cmdb/catalog"
)

var managedHosts = catalog.NewAssetCatalog(hostKind, "host", "appid", "host_name host_innerip group_id", "", nil)

func hostRecord(ctx context.Context, q reader, app, id string) (doc, error) {
	return catalogRow(ctx, q, managedHosts, app, id)
}

func findHostMatch(ctx context.Context, q reader, app, hostname, address string) (doc, error) {
	p := where(hostKind)
	p.Match("appid", app)
	if hostname != "" && address != "" {
		p.Args = append(p.Args, hostname, address)
		p.Conditions = append(p.Conditions, fmt.Sprintf("(payload->>'host_name'=$%d OR payload->>'host_innerip'=$%d)", len(p.Args)-1, len(p.Args)))
	} else if hostname != "" {
		p.Match("host_name", hostname)
	} else if address != "" {
		p.Match("host_innerip", address)
	} else {
		return nil, nil
	}
	return first(ctx, q, p)
}

func saveManagedHost(ctx context.Context, tx *sql.Tx, app, actor string, in doc) (doc, error) {
	return saveManagedHostWithSource(ctx, tx, app, app, actor, in, FieldSourceManual)
}

func saveManagedHostWithSource(ctx context.Context, tx *sql.Tx, project, app, actor string, in doc, source string) (doc, error) {
	hostname, address := in.Str("host_name"), in.Str("host_innerip")
	if net.ParseIP(address) == nil {
		return nil, NewRejected(400, "required param host_innerip is blank or is not valid.")
	}
	if hostname == "" || javaLength(hostname) > 32 {
		return nil, NewRejected(400, "required param host_name is blank contains more than 32 characters.")
	}
	if !cmdbHostName.MatchString(hostname) {
		return nil, NewRejected(400, "required param host_name is not valid.")
	}
	existing, err := findHostMatch(ctx, tx, app, hostname, address)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return nil, invalid("The host(host_name or host_innerip) already exists!")
	}
	in["id"], in["appid"] = newID(true), app
	if in.Str("lifecycle_status") == "" {
		in["lifecycle_status"] = HostLifecycleActive
	}
	if in.Str("channel_type") == "" {
		in["channel_type"] = computeHostChannelType(in)
	}
	if hostInt64(in["revision"]) < 1 {
		in["revision"] = 1
	}
	if err := normalizeHostMasterDataRefs(ctx, tx, app, in); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	RecordHostFieldSources(in, keys, source, now)
	if project == "" {
		project = app
	}
	if _, _, _, err := ApplyRegionRulesToHostTx(ctx, tx, project, in, now); err != nil {
		return nil, err
	}
	assetChanges(in, actor, true)
	return in, persist(ctx, tx, hostKind, in, true)
}

func updateManagedHost(ctx context.Context, tx *sql.Tx, app, actor string, change doc, binding bool) (doc, error) {
	id := change.Str("id")
	if !hasText(id) {
		return nil, invalid("required params id is blank.")
	}
	current, err := hostRecord(ctx, tx, app, id)
	if err != nil {
		return nil, err
	}
	if current == nil {
		return nil, invalid("invalid params, property is not exists.")
	}
	if v := change.Str("appid"); v != "" && v != app {
		return nil, invalid("bad request params, appid can't update.")
	}
	if v := change.Str("host_innerip"); v != "" && v != current.Str("host_innerip") {
		return nil, invalid("bad request params, hostInnerip can't update.")
	}
	if binding {
		if value, ok := change["service_group"]; ok {
			current["service_group"] = value
		}
	} else {
		changedKeys := make([]string, 0, len(change))
		for key, value := range change {
			switch key {
			case "id", "appid", "host_innerip", "created_by", "created_date", "last_updated_by", "last_updated_date", fieldSourcesKey,
				"lifecycle_status", "retired_at", "retired_by", "retire_reason":
				continue
			}
			if value != nil {
				current[key] = value
				changedKeys = append(changedKeys, key)
			}
		}
		RecordHostFieldSources(current, changedKeys, FieldSourceManual, time.Now().UTC())
		if err := normalizeHostMasterDataRefs(ctx, tx, app, current); err != nil {
			return nil, err
		}
	}
	assetChanges(current, actor, false)
	return current, persist(ctx, tx, hostKind, current, true)
}

func dropManagedHost(ctx context.Context, tx *sql.Tx, app string, row doc) error {
	if row == nil {
		return invalid("invalid params, host is not exists.")
	}
	hostname := row.Str("host_name")
	if hostname != "" {
		if _, err := tx.ExecContext(ctx, `DELETE FROM cmdb_account_hosts
			WHERE payload->>'appid'=$1 AND payload->>'host_name'=$2`,
			app, hostname); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM cmdb_processes
			WHERE kind=$1 AND payload->>'appid'=$2 AND payload->>'host_name'=$3`,
			hostProcessCatalog, app, hostname); err != nil {
			return err
		}
	}
	return remove(ctx, tx, hostKind, row.Str("id"))
}

type hostReportFailure struct {
	err  error
	host string
	data []doc
}

func (e hostReportFailure) Error() string { return e.err.Error() }

func (s service) reportHosts(w http.ResponseWriter, r *http.Request) {
	var body json.RawMessage
	if err := decodeJSON(w, r, &body); err != nil || len(body) == 0 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	// Agent Platform sends one host object through Runtime. CMDB's original
	// public endpoint also accepts batches, which retain their duplicate rules.
	single := body[0] == '{'
	if single {
		body = append(append([]byte{'['}, body...), ']')
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var in []doc
	if err := decoder.Decode(&in); err != nil || in == nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	var reportedNames []string
	out, err := assetWrite(s, r, func(ctx context.Context, tx *sql.Tx, app, actor string) (result, error) {
		data := []doc{}
		names := make([]string, 0, len(in))
		for _, item := range in {
			if item == nil {
				return result{}, invalid("主机记录不能为空")
			}
			row, created, err := receiveHostReport(ctx, tx, r.PathValue("project"), app, actor, item, single)
			if err != nil {
				if IsBusinessError(err) {
					return result{}, hostReportFailure{err, item.Str("host_name"), append(data, item)}
				}
				return result{}, err
			}
			data = append(data, row)
			if created || !single {
				names = append(names, row.Str("host_name"))
			}
			reportedNames = append(reportedNames, row.Str("host_name"))
		}
		if project := r.PathValue("project"); project != "" && len(names) > 0 {
			if _, err := refreshAssetHosts(ctx, tx, project, app, actor, names); err != nil {
				return result{}, err
			}
		}
		return success(data), nil
	})
	if err != nil {
		out = failure(err)
		if report, ok := err.(hostReportFailure); ok {
			detail, _ := json.Marshal(doc{"code": "201", "hostname": report.host, "message": report.err.Error()})
			out = result{Status: -1, Ret: -1, Message: string(detail), Data: report.data}
		}
	} else {
		s.refreshSaltHosts(r, reportedNames)
	}
	writeJSON(w, r, out)
}

func receiveHostReport(ctx context.Context, tx *sql.Tx, project, app, actor string, in doc, exact bool) (doc, bool, error) {
	in["appid"] = app
	name, address := in.Str("host_name"), in.Str("host_innerip")
	if exact {
		id, err := exactHostIdentity(ctx, tx, app, name, address)
		if errors.Is(err, ErrHostEnrollmentAsset) {
			return nil, false, invalid("主机名或内网地址已绑定本应用的另一主机")
		}
		if err != nil {
			return nil, false, err
		}
		if id != "" {
			return doc{"id": id, "appid": app, "host_name": name, "host_innerip": address}, false, nil
		}
	} else {
		existing, err := findHostMatch(ctx, tx, app, name, address)
		if err != nil {
			return nil, false, err
		}
		if existing != nil {
			in["created_by"], in["last_updated_by"] = actor, actor
			return in, false, nil
		}
	}
	row, err := saveManagedHostWithSource(ctx, tx, project, app, actor, in, FieldSourceCollected)
	return row, err == nil, err
}

// ReceiveAgentHostReport processes the same single-host input as /host/report.
// The caller commits the asset and the environment's report receipt together.
func ReceiveAgentHostReport(ctx context.Context, tx *sql.Tx, project, app, actor, name, address string) (bool, error) {
	if err := catalogLock(ctx, tx, app); err != nil {
		return false, err
	}
	_, created, err := receiveHostReport(ctx, tx, project, app, actor, doc{"host_name": name, "host_innerip": address}, true)
	if IsBusinessError(err) {
		return false, nil
	}
	if err == nil && created {
		_, err = refreshAssetHosts(ctx, tx, project, app, actor, []string{name})
	}
	return err == nil, err
}

func (s service) managedHost(w http.ResponseWriter, r *http.Request) {
	assetHandler(s, w, r, func(in doc) (result, error) {
		return assetWrite(s, r, func(ctx context.Context, tx *sql.Tx, app, actor string) (result, error) {
			switch r.Method {
			case http.MethodPost:
				project := r.PathValue("project")
				if project == "" {
					project = app
				}
				out, err := saveManagedHostWithSource(ctx, tx, project, app, actor, in, FieldSourceManual)
				return success(out), err
			case http.MethodPut:
				out, err := updateManagedHost(ctx, tx, app, actor, in, false)
				return success(out), err
			default:
				if !hasText(in.Str("id")) {
					return result{}, invalid("required params id is blank.")
				}
				out, err := hostRecord(ctx, tx, app, in.Str("id"))
				if err != nil {
					return result{}, err
				}
				return success(nil), dropManagedHost(ctx, tx, app, out)
			}
		})
	})
}

func (s service) batchManagedHosts(w http.ResponseWriter, r *http.Request) {
	var input []doc
	var ids []string
	operation := strings.TrimSuffix(r.URL.Path, "/")
	var err error
	if strings.HasSuffix(operation, "/batchDelete") {
		err = decodeJSON(w, r, &ids)
	} else {
		err = decodeJSON(w, r, &input)
	}
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	out, err := assetWrite(s, r, func(ctx context.Context, tx *sql.Tx, app, actor string) (result, error) {
		for _, id := range ids {
			if !hasText(id) {
				return result{}, invalid("required params id is blank.")
			}
			row, err := hostRecord(ctx, tx, app, id)
			if err != nil {
				return result{}, err
			}
			if err := dropManagedHost(ctx, tx, app, row); err != nil {
				return result{}, err
			}
		}
		if len(ids) > 0 {
			return success(nil), nil
		}
		if len(input) == 0 {
			return result{}, invalid("required params id is blank.")
		}
		var updated doc
		for _, d := range input {
			updated, err = updateManagedHost(ctx, tx, app, actor, d, strings.HasSuffix(operation, "/serviceBind"))
			if err != nil {
				return result{}, err
			}
		}
		return success(updated), nil
	})
	if err != nil {
		out = failure(err)
	}
	writeJSON(w, r, out)
}

func (s service) removeHostByIdentity(w http.ResponseWriter, r *http.Request) {
	assetHandler(s, w, r, func(in doc) (result, error) {
		return assetWrite(s, r, func(ctx context.Context, tx *sql.Tx, app, _ string) (result, error) {
			hostname, address := in.Str("host_name"), in.Str("host_innerip")
			if hostname == "" {
				hostname = in.Str("hostName")
			}
			if address == "" {
				address = in.Str("hostInnerip")
			}
			if hostname == "" && address == "" {
				return result{}, invalid("required params host name or ip is blank.")
			}
			p := where(hostKind)
			p.Match("appid", app)
			p.Optional("host_name", hostname)
			p.Optional("host_innerip", address)
			rows, err := many(ctx, tx, p, "seq", searchLimit, 0)
			if err != nil {
				return result{}, err
			}
			// All matching keys refer to the same application, including historic duplicates.
			for _, row := range rows {
				if err := dropManagedHost(ctx, tx, app, row); err != nil {
					return result{}, err
				}
			}
			return success(nil), nil
		})
	})
}
