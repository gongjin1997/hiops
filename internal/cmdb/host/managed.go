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
	"hiops/internal/cmdb/collect"
	"hiops/internal/httpx"
)

var managedHosts = catalog.NewAssetCatalog(catalog.HostKind, "host", "appid", "host_name host_innerip group_id", "", nil)

func HostRecord(ctx context.Context, q catalog.Reader, app, id string) (catalog.Doc, error) {
	return catalog.CatalogRow(ctx, q, managedHosts, app, id)
}

// FindHostMatch finds the host in use with this name or address. Retired hosts are
// left out (A-01), so a retired machine's name and address can be registered again.
func FindHostMatch(ctx context.Context, q catalog.Reader, app, hostname, address string) (catalog.Doc, error) {
	p := catalog.Where(catalog.HostKind)
	p.Match("appid", app)
	p.Conditions = append(p.Conditions, "lower(coalesce(payload->>'lifecycle_status',''))<>'retired' AND coalesce(payload->>'retired_at','')=''")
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
	return catalog.First(ctx, q, p)
}

func SaveManagedHost(ctx context.Context, tx *sql.Tx, app, actor string, in catalog.Doc) (catalog.Doc, error) {
	return SaveManagedHostWithSource(ctx, tx, app, app, actor, in, catalog.FieldSourceManual)
}

func SaveManagedHostWithSource(ctx context.Context, tx *sql.Tx, project, app, actor string, in catalog.Doc, source string) (catalog.Doc, error) {
	hostname, address := in.Str("host_name"), in.Str("host_innerip")
	if net.ParseIP(address) == nil {
		return nil, catalog.NewRejected(400, "required param host_innerip is blank or is not valid.")
	}
	if hostname == "" || catalog.JavaLength(hostname) > 32 {
		return nil, catalog.NewRejected(400, "required param host_name is blank contains more than 32 characters.")
	}
	if !catalog.HostNamePattern.MatchString(hostname) {
		return nil, catalog.NewRejected(400, "required param host_name is not valid.")
	}
	existing, err := FindHostMatch(ctx, tx, app, hostname, address)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return nil, catalog.Invalid("The host(host_name or host_innerip) already exists!")
	}
	in["id"], in["appid"] = catalog.NewID(true), app
	if in.Str("lifecycle_status") == "" {
		in["lifecycle_status"] = catalog.HostLifecycleActive
	}
	if in.Str("channel_type") == "" {
		in["channel_type"] = catalog.ComputeHostChannelType(in)
	}
	if catalog.HostInt64(in["revision"]) < 1 {
		in["revision"] = 1
	}
	if err := catalog.NormalizeHostMasterDataRefs(ctx, tx, app, in); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	catalog.RecordHostFieldSources(in, keys, source, now)
	if project == "" {
		project = app
	}
	if _, _, _, err := catalog.ApplyRegionRulesToHostTx(ctx, tx, project, in, now); err != nil {
		return nil, err
	}
	catalog.AssetChanges(in, actor, true)
	return in, catalog.Persist(ctx, tx, catalog.HostKind, in, true)
}

func UpdateManagedHost(ctx context.Context, tx *sql.Tx, app, actor string, change catalog.Doc, binding bool) (catalog.Doc, error) {
	id := change.Str("id")
	if !catalog.HasText(id) {
		return nil, catalog.Invalid("required params id is blank.")
	}
	current, err := HostRecord(ctx, tx, app, id)
	if err != nil {
		return nil, err
	}
	if current == nil {
		return nil, catalog.Invalid("invalid params, property is not exists.")
	}
	if v := change.Str("appid"); v != "" && v != app {
		return nil, catalog.Invalid("bad request params, appid can't update.")
	}
	if v := change.Str("host_innerip"); v != "" && v != current.Str("host_innerip") {
		return nil, catalog.Invalid("bad request params, hostInnerip can't update.")
	}
	if binding {
		if value, ok := change["service_group"]; ok {
			current["service_group"] = value
		}
	} else {
		changedKeys := make([]string, 0, len(change))
		for key, value := range change {
			switch key {
			case "id", "appid", "host_innerip", "created_by", "created_date", "last_updated_by", "last_updated_date", catalog.FieldSourcesKey,
				"lifecycle_status", "retired_at", "retired_by", "retire_reason":
				continue
			}
			if value != nil {
				current[key] = value
				changedKeys = append(changedKeys, key)
			}
		}
		catalog.RecordHostFieldSources(current, changedKeys, catalog.FieldSourceManual, time.Now().UTC())
		if err := catalog.NormalizeHostMasterDataRefs(ctx, tx, app, current); err != nil {
			return nil, err
		}
	}
	catalog.AssetChanges(current, actor, false)
	return current, catalog.Persist(ctx, tx, catalog.HostKind, current, true)
}

// dropManagedHosts 是旧 CMDB 接口（/host 的 DELETE、/host/batchDelete、/host/deleteByIpAndHostname）
// 删主机的入口。和主机资产页一样只打删除标记（决策 D59），走 DeleteHostsTx：忙碌的主机不能删，
// 一批里有一台不能删整批不删，关联节点和资产清单标为退役，写审计。主机行、账号关联和进程记录都留在库里。
// 旧接口的主机和平台表在同一个库（安装时的环境），同一个事务既当平台库也当环境库。
func dropManagedHosts(ctx context.Context, tx *sql.Tx, r *http.Request, app, actor string, rows []catalog.Doc) error {
	ids := make([]string, 0, len(rows))
	seen := make(map[string]bool, len(rows))
	for _, row := range rows {
		if row == nil {
			return catalog.Invalid("invalid params, host is not exists.")
		}
		if id := row.Str("id"); id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	project := r.PathValue("project")
	if project == "" {
		project = app
	}
	err := DeleteHostsTx(ctx, tx, tx, project, app, actor, ids)
	// 旧接口的响应只认 catalog 的业务错误，把拒绝原因原样带回去，不变成“存储操作失败”。
	var refused *httpx.ReleaseError
	if errors.As(err, &refused) {
		return catalog.Invalid(refused.Message)
	}
	return err
}

type hostReportFailure struct {
	err  error
	host string
	data []catalog.Doc
}

func (e hostReportFailure) Error() string { return e.err.Error() }

func (s service) ReportHosts(w http.ResponseWriter, r *http.Request) {
	var body json.RawMessage
	if err := catalog.DecodeJSON(w, r, &body); err != nil || len(body) == 0 {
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
	var in []catalog.Doc
	if err := decoder.Decode(&in); err != nil || in == nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	var reportedNames []string
	out, err := catalog.AssetWriteDB(s.DB, r, func(ctx context.Context, tx *sql.Tx, app, actor string) (catalog.Result, error) {
		data := []catalog.Doc{}
		names := make([]string, 0, len(in))
		for _, item := range in {
			if item == nil {
				return catalog.Result{}, catalog.Invalid("主机记录不能为空")
			}
			row, created, err := receiveHostReport(ctx, tx, r.PathValue("project"), app, actor, item, single)
			if err != nil {
				if msg, ok := catalog.BusinessErrorMessage(err); ok {
					return catalog.Result{}, hostReportFailure{catalog.Invalid(msg), item.Str("host_name"), append(data, item)}
				}
				return catalog.Result{}, err
			}
			data = append(data, row)
			if created || !single {
				names = append(names, row.Str("host_name"))
			}
			reportedNames = append(reportedNames, row.Str("host_name"))
		}
		if project := r.PathValue("project"); project != "" && len(names) > 0 {
			if _, err := collect.RefreshAssetHosts(ctx, tx, project, app, actor, names); err != nil {
				return catalog.Result{}, err
			}
		}
		return catalog.Success(data), nil
	})
	if err != nil {
		out = catalog.Failure(err)
		if report, ok := err.(hostReportFailure); ok {
			msg, _ := catalog.BusinessErrorMessage(report.err)
			detail, _ := json.Marshal(catalog.Doc{"code": "201", "hostname": report.host, "message": msg})
			out = catalog.Result{Status: -1, Ret: -1, Message: string(detail), Data: report.data}
		}
	} else {
		s.Collector.RefreshSaltHosts(r, reportedNames)
	}
	catalog.WriteJSON(w, r, out)
}

func receiveHostReport(ctx context.Context, tx *sql.Tx, project, app, actor string, in catalog.Doc, exact bool) (catalog.Doc, bool, error) {
	in["appid"] = app
	name, address := in.Str("host_name"), in.Str("host_innerip")
	if exact {
		id, err := collect.ExactHostIdentity(ctx, tx, app, name, address)
		if errors.Is(err, collect.ErrHostEnrollmentAsset) {
			return nil, false, catalog.Invalid("主机名或内网地址已绑定本应用的另一主机")
		}
		if err != nil {
			return nil, false, err
		}
		if id != "" {
			return catalog.Doc{"id": id, "appid": app, "host_name": name, "host_innerip": address}, false, nil
		}
	} else {
		existing, err := FindHostMatch(ctx, tx, app, name, address)
		if err != nil {
			return nil, false, err
		}
		if existing != nil {
			in["created_by"], in["last_updated_by"] = actor, actor
			return in, false, nil
		}
	}
	row, err := SaveManagedHostWithSource(ctx, tx, project, app, actor, in, catalog.FieldSourceCollected)
	return row, err == nil, err
}

// ReceiveAgentHostReport processes the same single-host input as /host/report.
// The caller commits the asset and the environment's report receipt together.
func ReceiveAgentHostReport(ctx context.Context, tx *sql.Tx, project, app, actor, name, address string) (bool, error) {
	if err := catalog.CatalogLock(ctx, tx, app); err != nil {
		return false, err
	}
	_, created, err := receiveHostReport(ctx, tx, project, app, actor, catalog.Doc{"host_name": name, "host_innerip": address}, true)
	if catalog.IsBusinessError(err) {
		return false, nil
	}
	if err == nil && created {
		_, err = collect.RefreshAssetHosts(ctx, tx, project, app, actor, []string{name})
	}
	return err == nil, err
}

func (s service) ManagedHost(w http.ResponseWriter, r *http.Request) {
	catalog.AssetHandler(w, r, func(in catalog.Doc) (catalog.Result, error) {
		return catalog.AssetWriteDB(s.DB, r, func(ctx context.Context, tx *sql.Tx, app, actor string) (catalog.Result, error) {
			switch r.Method {
			case http.MethodPost:
				project := r.PathValue("project")
				if project == "" {
					project = app
				}
				out, err := SaveManagedHostWithSource(ctx, tx, project, app, actor, in, catalog.FieldSourceManual)
				return catalog.Success(out), err
			case http.MethodPut:
				out, err := UpdateManagedHost(ctx, tx, app, actor, in, false)
				return catalog.Success(out), err
			default:
				if !catalog.HasText(in.Str("id")) {
					return catalog.Result{}, catalog.Invalid("required params id is blank.")
				}
				out, err := HostRecord(ctx, tx, app, in.Str("id"))
				if err != nil {
					return catalog.Result{}, err
				}
				return catalog.Success(nil), dropManagedHosts(ctx, tx, r, app, actor, []catalog.Doc{out})
			}
		})
	})
}

func (s service) BatchManagedHosts(w http.ResponseWriter, r *http.Request) {
	var input []catalog.Doc
	var ids []string
	operation := strings.TrimSuffix(r.URL.Path, "/")
	var err error
	if strings.HasSuffix(operation, "/batchDelete") {
		err = catalog.DecodeJSON(w, r, &ids)
	} else {
		err = catalog.DecodeJSON(w, r, &input)
	}
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	out, err := catalog.AssetWriteDB(s.DB, r, func(ctx context.Context, tx *sql.Tx, app, actor string) (catalog.Result, error) {
		if len(ids) > 0 {
			rows := make([]catalog.Doc, 0, len(ids))
			for _, id := range ids {
				if !catalog.HasText(id) {
					return catalog.Result{}, catalog.Invalid("required params id is blank.")
				}
				row, err := HostRecord(ctx, tx, app, id)
				if err != nil {
					return catalog.Result{}, err
				}
				rows = append(rows, row)
			}
			return catalog.Success(nil), dropManagedHosts(ctx, tx, r, app, actor, rows)
		}
		if len(input) == 0 {
			return catalog.Result{}, catalog.Invalid("required params id is blank.")
		}
		var updated catalog.Doc
		for _, d := range input {
			updated, err = UpdateManagedHost(ctx, tx, app, actor, d, strings.HasSuffix(operation, "/serviceBind"))
			if err != nil {
				return catalog.Result{}, err
			}
		}
		return catalog.Success(updated), nil
	})
	if err != nil {
		out = catalog.Failure(err)
	}
	catalog.WriteJSON(w, r, out)
}

func (s service) RemoveHostByIdentity(w http.ResponseWriter, r *http.Request) {
	catalog.AssetHandler(w, r, func(in catalog.Doc) (catalog.Result, error) {
		return catalog.AssetWriteDB(s.DB, r, func(ctx context.Context, tx *sql.Tx, app, actor string) (catalog.Result, error) {
			hostname, address := in.Str("host_name"), in.Str("host_innerip")
			if hostname == "" {
				hostname = in.Str("hostName")
			}
			if address == "" {
				address = in.Str("hostInnerip")
			}
			if hostname == "" && address == "" {
				return catalog.Result{}, catalog.Invalid("required params host name or ip is blank.")
			}
			p := catalog.Where(catalog.HostKind)
			p.Match("appid", app)
			p.Optional("host_name", hostname)
			p.Optional("host_innerip", address)
			rows, err := catalog.Many(ctx, tx, p, "seq", catalog.SearchLimit, 0)
			if err != nil {
				return catalog.Result{}, err
			}
			// All matching keys refer to the same application, including historic duplicates.
			return catalog.Success(nil), dropManagedHosts(ctx, tx, r, app, actor, rows)
		})
	})
}
