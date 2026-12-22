package collect

import (
	"context"
	"database/sql"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/cmdb/catalog"
)

// HostAgentProvision submits a trusted installation for an already registered
// node. The platform rechecks authentication and binds the job to the node.
type HostAgentProvision func(*http.Request, string, string) (string, bool, error)

// HostAgentEnrollment asks the platform to authorize and reserve one owned asset.
type HostAgentEnrollment func(*http.Request, string, string, string) (agentproto.EnrollRecord, error)

func RejectHostEnrollment(message string) error { return catalog.Invalid(message) }

func writeHostAgentResult(w http.ResponseWriter, r *http.Request, out catalog.Result) {
	out.Code = 200
	if out.Status != 200 {
		out.Code = 201
	}
	catalog.WriteJSON(w, r, out)
}

func (s service) PrepareHostAgent(w http.ResponseWriter, r *http.Request) {
	var in struct {
		IP          string       `json:"hostIp"`
		Name        string       `json:"hostName"`
		Environment string       `json:"environment"`
		MasterID    *json.Number `json:"masterId"`
		MasterIP    string       `json:"masterIp"`
	}
	if err := catalog.DecodeJSON(w, r, &in); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	project := r.PathValue("project")
	in.IP, in.Name = strings.TrimSpace(in.IP), strings.TrimSpace(in.Name)
	if project == "" || net.ParseIP(in.IP) == nil || !catalog.HostNamePattern.MatchString(in.Name) || len(in.Name) > 253 {
		writeHostAgentResult(w, r, catalog.Failure(catalog.Invalid("当前环境、主机名和主机 IP 不能为空或格式无效")))
		return
	}
	var offlineNode string
	var firstEnrollment, checkSaltHost bool
	var hostID string
	var expectedMasterID int64
	var expectedMasterIP string
	out, err := catalog.AssetWriteDB(s.DB, r, func(ctx context.Context, tx *sql.Tx, app, actor string) (catalog.Result, error) {
		p := catalog.Where(catalog.HostKind)
		p.Match("appid", app)
		p.Match("host_name", in.Name)
		p.Match("host_innerip", in.IP)
		host, err := catalog.First(ctx, tx, p)
		if err != nil {
			return catalog.Result{}, err
		}
		if host == nil {
			return catalog.Result{}, catalog.Invalid("当前应用未登记该主机")
		}
		hostID = host.Str("id")
		// An explicit historical selector belongs to the current environment's
		// master registry. The DTO gives an ID precedence over an IP.
		if in.MasterID != nil || in.MasterIP != "" {
			var bound bool
			if in.MasterID != nil {
				id, parseErr := in.MasterID.Int64()
				if parseErr != nil {
					return catalog.Result{}, catalog.Invalid("master不存在")
				}
				expectedMasterID = id
				err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM node_salt_masters WHERE id=$1)", id).Scan(&bound)
			} else if ip := net.ParseIP(in.MasterIP); ip != nil {
				expectedMasterIP = ip.String()
				err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM node_salt_masters WHERE address=$1::inet)", ip.String()).Scan(&bound)
			}
			if err != nil {
				return catalog.Result{}, err
			}
			if !bound {
				return catalog.Result{}, catalog.Invalid("master不存在")
			}
		}
		rows, err := tx.QueryContext(ctx, `SELECT id, coalesce(last_seen >= statement_timestamp()-`+agentproto.OnlineWindowSQL+`,false),
 n.token_hash=''
 FROM node_agents n WHERE project_id=$1 AND name=$2 AND address=$3 AND disabled_at IS NULL
 ORDER BY id LIMIT 2 FOR SHARE`, project, in.Name, in.IP)
		if err != nil {
			return catalog.Result{}, err
		}
		defer rows.Close()
		var node string
		var online, reserved bool
		for rows.Next() {
			if node != "" {
				return catalog.Result{}, catalog.Invalid("主机匹配多个登记节点")
			}
			if err := rows.Scan(&node, &online, &reserved); err != nil {
				return catalog.Result{}, err
			}
		}
		if err := rows.Err(); err != nil {
			return catalog.Result{}, err
		}
		if err := rows.Close(); err != nil {
			return catalog.Result{}, err
		}
		if node == "" || reserved {
			if node == "" {
				checkSaltHost = true
			}
			firstEnrollment = true
			return catalog.Result{}, catalog.Invalid("此主机需要先签发首次接入票据")
		}
		if !online {
			offlineNode = node
			return catalog.Result{}, catalog.Invalid("节点已登记，等待 Go Agent 首次或最近心跳")
		}
		if _, err := RefreshAssetHosts(ctx, tx, project, app, actor, []string{in.Name}); err != nil {
			return catalog.Result{}, err
		}
		out := catalog.Success(catalog.Doc{"hostName": in.Name, "hostIp": in.IP, "nodeId": node, "status": "online"})
		out.Message = "主机已纳管，无需重复安装！"
		return out, nil
	})
	if err != nil {
		out = catalog.Failure(err)
		if checkSaltHost && s.SaltScanner != nil {
			app, actor := catalog.RequestApp(r), r.Header.Get("userid")
			scanCtx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
			observations, scanErr := s.SaltScanner(scanCtx, project, app, actor, []string{in.Name})
			cancel()
			if scanErr == nil && len(observations) == 1 {
				observation := observations[0]
				masterMatches := (expectedMasterID == 0 || observation.MasterID == expectedMasterID) &&
					(expectedMasterIP == "" || observation.MasterIP == expectedMasterIP)
				if observation.Online && observation.HostName == in.Name && observation.HostIP == in.IP && observation.AssetID == hostID && masterMatches {
					var applied bool
					_, writeErr := catalog.AssetWriteDB(s.DB, r, func(ctx context.Context, tx *sql.Tx, app, actor string) (catalog.Result, error) {
						ok, err := applySaltHostObservation(ctx, tx, project, app, actor, observation, true)
						applied = ok
						return catalog.Success(nil), err
					})
					if writeErr == nil && applied {
						firstEnrollment = false
						out = catalog.Success(catalog.Doc{"hostName": in.Name, "hostIp": in.IP, "minionId": observation.MinionID, "transport": "salt", "status": "online"})
						out.Message = "主机已纳管，无需重复安装！"
					}
				}
			}
		}
		if firstEnrollment && s.EnrollAgent != nil {
			record, issueErr := s.EnrollAgent(r, in.Name, in.IP, in.Environment)
			if issueErr != nil {
				out = catalog.Failure(issueErr)
			} else {
				out = catalog.Success(struct {
					agentproto.EnrollRecord
					HostName string `json:"hostName"`
					HostIP   string `json:"hostIp"`
				}{record, in.Name, in.IP})
				out.Total = 1
				out.Message = "已签发首次接入票据，请在目标主机启动 Go Agent"
			}
		}
		if offlineNode != "" && s.ProvisionAgent != nil {
			job, matched, err := s.ProvisionAgent(r, in.Name, in.IP)
			switch {
			case err != nil:
				out = catalog.Failure(catalog.Invalid("当前环境未能受理已登记节点的安装"))
			case matched && job != "":
				out = catalog.Success(catalog.Doc{"hostName": in.Name, "hostIp": in.IP, "nodeId": offlineNode, "requestId": job, "status": "queued"})
				out.Message = "已提交节点安装，等待实际回执"
			}
		}
	}
	writeHostAgentResult(w, r, out)
}
