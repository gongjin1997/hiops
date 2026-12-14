// Package collect binds each admitted file to one managed node and one
// execution target. Requests cannot select a backend or a physical path.
package collect

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"sync"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/environment/filestore"
	"hiops/internal/exec"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/keyring"
	"hiops/internal/store"
)

const (
	Prefix = "ops-collect-v1/"

	Retention = 24 * time.Hour
)

var ErrDenied = errors.New("文件收集授权、目标或回执不可用")
var ErrStorage = errors.New("请在集成配置中为本环境的文件收集选择可用对象存储")
var ErrExpired = errors.New("文件收集下载已失效")

func declares(r *http.Request, username string) bool {
	return len(r.Header.Values(agentproto.CollectionHeader)) == 1 && len(r.Header.Values(agentproto.CollectionUserHeader)) == 1 &&
		r.Header.Get(agentproto.CollectionHeader) == agentproto.CollectionVersion && r.Header.Get(agentproto.CollectionUserHeader) == username
}

type capability struct {
	options            bool
	app, user, binding string
	expires            time.Time
}
type registration struct{ env, node string }

var capabilities = struct {
	sync.Mutex
	nodes map[registration]capability
	sweep time.Time
}{nodes: make(map[registration]capability)}

// Only the authenticated node claim endpoint may announce support. Never
// infer a username from a browser header or treat a heartbeat as capability.
// The process-local hint expires on restart and is rechecked at every handoff.
func Observe(env, app, node, credential string, r *http.Request) string {
	key := registration{env, node}
	user := r.Header.Get(agentproto.CollectionUserHeader)
	capabilities.Lock()
	defer capabilities.Unlock()
	if !declares(r, user) || !agentproto.ValidCollectionUser(user) || app == "" || node == "" || credential == "" {
		delete(capabilities.nodes, key)
		return ""
	}
	now := time.Now()
	if !now.Before(capabilities.sweep) {
		for k, c := range capabilities.nodes {
			if !now.Before(c.expires) {
				delete(capabilities.nodes, k)
			}
		}
		capabilities.sweep = now.Add(time.Minute)
	}
	capabilities.nodes[key] = capability{SupportsOptions(r), app, user, store.TokenDigest(credential), now.Add(90 * time.Second)}
	return user
}

func available(env, node, credential, user string, options bool) string {
	capabilities.Lock()
	defer capabilities.Unlock()
	c := capabilities.nodes[registration{env, node}]
	if options && !c.options || c.binding != store.TokenDigest(credential) || c.user != user || !time.Now().Before(c.expires) {
		return ""
	}
	return c.app
}

// The scoped transaction sees environment data first and control tables
// second. Refuse a missing or mismatched namespace, even for the default app.
func Scoped(ctx context.Context, tx *sql.Tx, env string, fn func() error) error {
	var ns, base string
	if err := tx.QueryRowContext(ctx, `SELECT namespace,current_schema() FROM env_storages WHERE environment_id=$1`, env).Scan(&ns, &base); err != nil {
		return err
	}
	if env == "" || ns != store.EnvSchemaPrefix+store.TokenDigest(base + "\x00" + env)[:32] {
		return ErrDenied
	}
	return store.WithEnvironmentScope(ctx, tx, ns, fn)
}

type Plan struct {
	Collection    *agentproto.CollectionOptions `json:"collection,omitempty"`
	DirectoryHash string                        `json:"directoryHash,omitempty"`
	storage       filestore.Ref                 // resolved inside the admission transaction, never from JSON
	Hosts         []string                      `json:"hosts"`
	Path          string                        `json:"path"`
	User          string                        `json:"executeUser"`
	Account       string                        `json:"accountId"`
	App           string                        `json:"appId"`
	Confirm       string                        `json:"confirmEnvironment,omitempty"`
}

func authorized(ctx context.Context, tx *sql.Tx, env, actor string, p Plan) error {
	if _, err := p.resolved(ctx, tx, env, false); err != nil {
		return err
	}
	if !agentproto.ValidCollectionUser(p.User) || p.Account == "" || p.App == "" {
		return ErrDenied
	}
	dec, err := iam.Evaluate(ctx, tx, iam.AuthzRequest{SubjectID: actor, EnvID: env, ScopeType: perm.ScopeEnvironment, Permission: perm.PermOpsCollectExecute})
	if err != nil {
		return err
	}
	if !dec.Allowed {
		return ErrDenied
	}
	if err = httpx.RequireProductionConfirm(ctx, tx, env, p.Confirm); err != nil {
		return ErrDenied
	}
	var ok bool
	err = tx.QueryRowContext(ctx, `SELECT count(*)=1 AND bool_and(id=$3 AND auth_kind='os_user') FROM ops_execution_accounts WHERE env_id=$1 AND username=$2`, env, p.User, p.Account).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return ErrDenied
	}
	return nil
}

func (p *Plan) Check(ctx context.Context, tx *sql.Tx, env, actor, key string, fields *httpx.FieldErrors) error {
	root, err := p.directory(ctx, tx, env, true)
	if err != nil {
		return err
	}
	if root != "" {
		p.DirectoryHash = store.TokenDigest(root)
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT count(*),coalesce(min(id) FILTER(WHERE auth_kind='os_user'),'') FROM ops_execution_accounts WHERE env_id=$1 AND username=$2`, env, p.User).Scan(&count, &p.Account); err != nil {
		return err
	}
	if count != 1 || p.Account == "" {
		fields.Add("executeUser", "请选择当前环境唯一登记的系统执行账号")
		return nil
	}
	if keyring.ValidateRequiredCredentialKey(key) != nil {
		return ErrStorage
	}
	return Scoped(ctx, tx, env, func() error {
		input := make([]exec.Target, len(p.Hosts))
		for i, host := range p.Hosts {
			input[i].HostName = host
		}
		targets, err := exec.ResolveHostChannelsTx(ctx, tx, env, input, false)
		if errors.Is(err, exec.ErrHostRetired) || errors.Is(err, exec.ErrHostUnregistered) {
			fields.Add("hosts", "请选择当前环境内已登记、未退役且唯一的受管节点")
			return nil
		}
		if err != nil {
			return err
		}
		for _, node := range targets {
			var online bool
			err := tx.QueryRowContext(ctx, `SELECT coalesce(last_seen>clock_timestamp()-interval '2 minutes',false) FROM node_agents WHERE project_id=$1 AND id=$2`, env, node.NodeID).Scan(&online)
			if err != nil {
				return err
			}
			if !online {
				fields.Add("hosts", "所选节点当前不在线")
				return nil
			}
			app := available(env, node.NodeID, node.CredentialHash, p.User, p.Collection != nil)
			if app == "" && p.Collection != nil {
				return ErrOptions
			}
			if app == "" || p.App != "" && p.App != app {
				return ErrDenied
			}
			p.App = app
		}
		if err := authorized(ctx, tx, env, actor, *p); err != nil {
			return err
		}
		ref, err := filestore.Selection(ctx, tx, env, key)
		if err != nil {
			return ErrStorage
		}
		p.storage = ref
		return nil
	})
}
