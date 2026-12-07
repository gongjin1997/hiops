package legacyconfigcenter

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// RuntimeSettings holds the instance gateway and its operation selectors. The
// gateway returns an IAM token directly, and routes subsequent calls by appKey.
type RuntimeSettings struct {
	Endpoint, Method, AppID, Enterprise, Account, Password  string
	TokenKey, EnterprisesKey, ProjectsKey, BaseKey, PushKey string
}
type RuntimeClient struct {
	settings RuntimeSettings
	db       *sql.DB
	http     *http.Client
}

func NewRuntimeClient(db *sql.DB, settings RuntimeSettings) (*RuntimeClient, error) {
	u, err := url.Parse(settings.Endpoint)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.Fragment != "" {
		return nil, errors.New("配置中心网关地址无效")
	}
	if settings.Method == "" {
		settings.Method = http.MethodPost
	}
	return &RuntimeClient{settings, db, &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}
func (c *RuntimeClient) call(ctx context.Context, key string, headers map[string]string, body map[string]any) (map[string]any, error) {
	if key == "" {
		return nil, errors.New("未配置网关操作键")
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, strings.ToUpper(c.settings.Method), c.settings.Endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("appKey", key)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, errors.New("连接集成网关失败")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		// Remote error bodies may contain tokens or the account used to obtain one.
		return nil, fmt.Errorf("集成网关 HTTP %d", res.StatusCode)
	}
	var data map[string]any
	d := json.NewDecoder(res.Body)
	d.UseNumber()
	if err = d.Decode(&data); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, nil
		}
		return nil, errors.New("网关响应解析失败")
	}
	return data, nil
}
func (c *RuntimeClient) query(ctx context.Context, key string, headers map[string]string, kind string) (map[string]any, error) {
	cfg := c.settings
	token, err := c.call(ctx, cfg.TokenKey, map[string]string{"appid": cfg.AppID, "userid": "createService"}, map[string]any{"data": map[string]any{"type": "JWT-Token", "attributes": map[string]any{"method": "CREATE", "account": cfg.Account, "secret": cfg.Password, "project": cfg.AppID, "enterprise": cfg.Enterprise}}})
	if err != nil {
		return map[string]any{"error": "查询IAM基础主数据获取token失败!" + err.Error()}, nil
	}
	if text(token["access_token"]) == "" {
		return map[string]any{"error": "查询IAM基础主数据获取token失败!null"}, nil
	}
	headers["Authorization"] = text(token["access_token"])
	data, err := c.call(ctx, key, headers, map[string]any{})
	if err != nil {
		return map[string]any{"error": kind + ";" + err.Error()}, nil
	}
	return data, nil
}
func (c *RuntimeClient) EnterpriseList(ctx context.Context) (map[string]any, error) {
	return c.query(ctx, c.settings.EnterprisesKey, map[string]string{"appid": c.settings.AppID, "path": "/root", "moduleName": "enterprise"}, "查询IAM基础主数据请求调用失败")
}
func (c *RuntimeClient) ProjectList(ctx context.Context, q ProjectQuery) (map[string]any, error) {
	return c.query(ctx, c.settings.ProjectsKey, map[string]string{"appid": c.settings.AppID, "enterprise": q.Enterprise, "page": fmt.Sprint(q.Page), "size": fmt.Sprint(q.Size), "condition": q.Condition}, "IAM查询企业应用列表失败")
}
func (c *RuntimeClient) BaseData(ctx context.Context, app, enterprise string) (map[string]any, error) {
	data, err := c.query(ctx, c.settings.BaseKey, map[string]string{"appid": app, "enterpriseid": enterprise}, "查询IAM基础主数据请求调用失败")
	if err != nil || text(data["error"]) != "" {
		return data, err
	}
	return object(object(data["data"])["attributes"]), nil
}

// PushSchema keeps the acceptance of a metadata push separate from its HTTP
// delivery. A worker never automatically repeats an ambiguous delivery.
const PushSchema = `
CREATE TABLE legacy_cmdb_push (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 app_id text NOT NULL, actor text NOT NULL, payload jsonb NOT NULL,
 state text NOT NULL DEFAULT 'pending' CHECK(state IN('pending','sending','delivered','failed','unknown')),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 started_at timestamptz, finished_at timestamptz, last_error text
);
CREATE INDEX legacy_cmdb_pending_push ON legacy_cmdb_push(id) WHERE state='pending';`

const DestinationSchema = `ALTER TABLE legacy_cmdb_push ADD COLUMN destination text NOT NULL DEFAULT 'gateway' CHECK(destination IN ('gateway','native'));`

func (c *RuntimeClient) EnqueueCMDB(ctx context.Context, app, actor string, body map[string]any) error {
	if c.settings.PushKey == "" {
		return errors.New("未配置 CMDB 推送操作键")
	}
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	_, err = c.db.ExecContext(ctx, "INSERT INTO legacy_cmdb_push(app_id,actor,payload) VALUES($1,$2,$3)", app, actor, string(data))
	return err
}
func (c *RuntimeClient) deliver(ctx context.Context) (bool, error) {
	// A slow or lost acknowledgement cannot safely be retried against this protocol.
	if _, err := c.db.ExecContext(ctx, `UPDATE legacy_cmdb_push SET state='unknown',finished_at=clock_timestamp(),last_error='投递结果待核对' WHERE destination='gateway' AND state='sending' AND started_at<clock_timestamp()-interval '2 minutes'`); err != nil {
		return false, err
	}
	var id int64
	var app, actor string
	var raw []byte
	err := c.db.QueryRowContext(ctx, `UPDATE legacy_cmdb_push SET state='sending',started_at=clock_timestamp() WHERE id=(SELECT id FROM legacy_cmdb_push WHERE destination='gateway' AND state='pending' ORDER BY id FOR UPDATE SKIP LOCKED LIMIT 1) RETURNING id,app_id,actor,payload`).Scan(&id, &app, &actor, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	data := map[string]any{}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	state := "delivered"
	var reason any
	if err = d.Decode(&data); err != nil {
		state, reason = "failed", "保存的报文无效"
	} else if _, err = c.call(ctx, c.settings.PushKey, map[string]string{"appid": app, "userid": actor}, data); err != nil {
		state, reason = "unknown", err.Error()
	}
	_, err = c.db.ExecContext(ctx, "UPDATE legacy_cmdb_push SET state=$2,last_error=$3,finished_at=clock_timestamp() WHERE id=$1 AND state='sending'", id, state, reason)
	return true, err
}
func (c *RuntimeClient) Run(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for ctx.Err() == nil {
		work, err := c.deliver(ctx)
		if work && err == nil {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
