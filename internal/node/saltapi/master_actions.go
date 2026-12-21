package saltapi

import (
	"database/sql"
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/httpx"
	"hiops/internal/keyring"
	"hiops/internal/node/salt"
	"hiops/internal/outbound"
)

type NodeSaltMasterUpdateRequest struct {
	Revision int64  `json:"revision" label:"当前主控修订" required:"true" minimum:"1"`
	Endpoint string `json:"endpoint" label:"Salt 主控接口地址" required:"true"`
	Address  string `json:"address" label:"主控 IP 地址" required:"true"`
	Username string `json:"username" label:"主控认证用户名" required:"true" minLength:"3"`
	Password string `json:"password,omitempty" label:"新认证密码" desc:"更换连接身份时必填" writeOnly:"true"`
}

type NodeSaltMasterDetail struct {
	ID          int64     `json:"id" label:"主控编号" required:"true"`
	Revision    int64     `json:"revision" label:"主控修订" required:"true"`
	Endpoint    string    `json:"endpoint" label:"接口地址" required:"true"`
	Address     string    `json:"address" label:"主控地址" required:"true"`
	Username    string    `json:"username" label:"认证用户名" required:"true"`
	HasPassword bool      `json:"hasPassword" label:"已设置密码" required:"true"`
	Status      string    `json:"status" label:"连接状态" required:"true"`
	Running     string    `json:"running" label:"运行状态" required:"true"`
	CreatedAt   time.Time `json:"createdAt" label:"创建时间" required:"true"`
	UpdatedAt   time.Time `json:"updatedAt" label:"更新时间" required:"true"`
}

type NodeSaltMasterScanRequest struct {
	Revision int64 `json:"revision" label:"当前主控修订" required:"true" minimum:"1"`
}

type NodeSaltMasterScanResult struct {
	ID       int64  `json:"id" label:"主控编号" required:"true"`
	Revision int64  `json:"revision" label:"主控修订" required:"true"`
	Status   string `json:"status" label:"连接状态" required:"true"`
	Running  string `json:"running" label:"运行状态" required:"true"`
}

var masterChanged = &httpx.ReleaseError{Status: 409, Message: "主控登记已变化，请刷新后重试"}

func saltMasterID(w http.ResponseWriter, r *http.Request, revision int64) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		httpx.Fail(w, 404, "主控不存在")
		return 0, false
	}
	if revision < 1 {
		httpx.FailField(w, "revision", "请提供当前主控修订")
		return 0, false
	}
	return id, true
}

func (s *Service) handleUpdateMaster(w http.ResponseWriter, r *http.Request) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	var in NodeSaltMasterUpdateRequest
	if !httpx.DecodeLimit(w, r, &in, 32<<10) {
		return
	}
	id, ok := saltMasterID(w, r, in.Revision)
	if !ok {
		return
	}
	in.Endpoint = strings.TrimRight(strings.TrimSpace(in.Endpoint), "/")
	in.Username = strings.TrimSpace(in.Username)
	addr, e := netip.ParseAddr(strings.TrimSpace(in.Address))
	var fe httpx.FieldErrors
	if e != nil || addr.Zone() != "" {
		fe.Add("address", "请填写有效的主控 IP 地址")
	}
	if len(in.Username) < 3 || strings.ContainsAny(in.Username, "\r\n\x00") {
		fe.Add("username", "请填写有效的主控用户名")
	}
	u, e := url.Parse(in.Endpoint)
	if e != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") {
		fe.Add("endpoint", "请填写有效的主控接口地址")
	} else if err := outbound.CheckPurposeURLForSave(r.Context(), nil, outbound.Purpose{Name: "salt-master"}, in.Endpoint); err != nil {
		fe.Add("endpoint", "主控地址未通过出站安全校验")
	}
	if in.Password == "********" {
		fe.Add("password", "请填写新密码或留空保留原凭据")
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	in.Address = addr.String()
	var result NodeSaltMasterDetail
	ctx := r.Context()
	missing := errors.New("更换连接身份时请重新提供密码")
	err := m.transaction(r, true, func(tx *sql.Tx, _ string) error {
		var current int64
		var same, v1 bool
		if err := tx.QueryRowContext(ctx, `SELECT revision,endpoint=$2 AND address=$3::inet AND username=$4,
 coalesce(properties->>'source'='api_v1',false) FROM node_salt_masters WHERE id=$1 FOR UPDATE`, id, in.Endpoint, in.Address, in.Username).Scan(&current, &same, &v1); err != nil {
			return err
		}
		if current != in.Revision {
			return masterChanged
		}
		if !same && in.Password == "" {
			return missing
		}
		var sealed []byte
		if in.Password != "" {
			var err error
			sealed, err = keyring.SealCredential(s.CredentialKey, keyring.SaltMasterOwner(m.env, id, in.Address, v1), in.Password)
			if err != nil {
				return err
			}
		}
		// Never re-use the previous endpoint's secret at a different
		// address. Preserve the original credential scope and auth module.
		err := tx.QueryRowContext(ctx, `UPDATE node_salt_masters SET endpoint=$2,address=$3::inet,username=$4,
 secret=CASE WHEN $9 THEN $5::bytea ELSE secret END,state='configured',running='unknown',updater=$6,updated=clock_timestamp(),
 revision=revision+1,properties=CASE WHEN properties->>'sendFileUrl'=endpoint||$7
 THEN jsonb_set(properties,'{sendFileUrl}',to_jsonb($2::text||$7)) ELSE properties END
 WHERE id=$1 AND revision=$8 RETURNING id,revision,endpoint,host(address),username,length(secret)>0,state,running,created,updated`,
			id, in.Endpoint, in.Address, in.Username, sealed, m.actor.ID, httpx.LegacyPrefix+"/opsFile/api/fileManager/upLoadFile", current, in.Password != "").
			Scan(&result.ID, &result.Revision, &result.Endpoint, &result.Address, &result.Username, &result.HasPassword, &result.Status, &result.Running, &result.CreatedAt, &result.UpdatedAt)
		if err != nil {
			return err
		}
		return m.audit(ctx, tx, "node.salt.master.update", r.PathValue("id"), map[string]any{"revision": result.Revision})
	})
	if err != nil {
		var pg *pq.Error
		switch {
		case errors.Is(err, missing):
			httpx.FailField(w, "password", missing.Error())
		case errors.As(err, &pg) && pg.Code == "23505":
			httpx.Fail(w, 409, "主控地址已存在")
		default:
			httpx.RespondReleaseError(w, err)
		}
		return
	}
	httpx.WriteJSON(w, 200, result)
}

func (s *Service) handleScanMaster(w http.ResponseWriter, r *http.Request) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	var in NodeSaltMasterScanRequest
	if !httpx.DecodeLimit(w, r, &in, 4<<10) {
		return
	}
	id, ok := saltMasterID(w, r, in.Revision)
	if !ok {
		return
	}
	ctx := r.Context()
	err := m.transaction(r, true, func(tx *sql.Tx, _ string) error {
		var current int64
		if err := tx.QueryRowContext(ctx, `SELECT revision FROM node_salt_masters WHERE id=$1`, id).Scan(&current); err != nil {
			return err
		}
		if current != in.Revision {
			return masterChanged
		}
		return nil
	})
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	// Hold no database locks across a network operation. Only the same
	// registration and a still-authorized session may publish the result.
	online, err := salt.CheckRegisteredMaster(ctx, m.db, m.env, s.CredentialKey, id, in.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		err = masterChanged
	}
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	state := "fail"
	if online {
		state = "ok"
	}
	err = m.transaction(r, true, func(tx *sql.Tx, _ string) error {
		var saved int64
		err := tx.QueryRowContext(ctx, `UPDATE node_salt_masters SET state=$3,running=$3 WHERE id=$1 AND revision=$2 RETURNING id`, id, in.Revision, state).Scan(&saved)
		if errors.Is(err, sql.ErrNoRows) {
			return masterChanged
		}
		if err != nil {
			return err
		}
		return m.audit(ctx, tx, "node.salt.master.scan", r.PathValue("id"), map[string]any{"revision": in.Revision, "status": state})
	})
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, NodeSaltMasterScanResult{ID: id, Revision: in.Revision, Status: state, Running: state})
}
