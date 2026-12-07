package legacyappmodel

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"
)

func (s service) executeIACScript(r *http.Request, in document) (reply, error) {
	app, actor := appID(r), r.Header.Get("userid")
	hosts, err := readIACHosts(in["hosts"])
	command := in.string("command")
	if err != nil {
		return reply{}, err
	}
	if app == "" || actor == "" || strings.TrimSpace(command) == "" || len(command) > 64<<10 || strings.ContainsRune(command, 0) {
		return reply{}, modelError("请提供调用应用及有效的执行命令")
	}
	if in.string("agent") == "go" || in.string("agent") == "" && s.useIACBuiltin(r, command) {
		return s.executeIACBuiltin(r, hosts, command)
	}
	cloud := s.provider.iacScriptCloud(r.PathValue("project"), app)
	if s.checkManagedTargets == nil || cloud == nil || cloud.catalog.SaltAPIKey == "" {
		return reply{}, modelError("未配置原 IaC 主机执行提供方")
	}
	approved, err := cloud.approvedSaltCommand(r, "root", command)
	if err != nil {
		return reply{}, err
	}
	allowed, err := s.checkManagedTargets(r, hosts)
	if err != nil {
		return reply{}, err
	}
	if !allowed {
		return reply{}, modelError("当前环境未授权执行这些节点")
	}
	masters, err := cloud.checkSaltNodes(r.Context(), app, actor, hosts)
	if err != nil {
		return reply{}, err
	}
	// Recheck the application membership and node enrollment after health polling.
	allowed, err = s.checkManagedTargets(r, hosts)
	if err != nil {
		return reply{}, err
	}
	if !allowed {
		return reply{}, modelError("节点或环境授权已变更")
	}
	hostOutput, err := cloud.runSaltCommand(r.Context(), app, actor, hosts, approved, "root", "100", masters)
	if err != nil {
		return reply{}, err
	}
	s.record(r, "iac.exec.script", strings.Join(hosts, ","))
	return reply{Code: "200", Data: hostOutput}, nil
}

func readIACHosts(raw any) ([]string, error) {
	hosts, ok := raw.([]any)
	if !ok || len(hosts) == 0 || len(hosts) > 100 {
		return nil, modelError("执行主机须为有效列表")
	}
	seen := make(map[string]bool, len(hosts))
	out := make([]string, 0, len(hosts))
	for _, item := range hosts {
		host, ok := item.(string)
		if !ok || !validCloudComputeID(host) || seen[host] {
			return nil, modelError("主机名称无效或重复")
		}
		seen[host] = true
		out = append(out, host)
	}
	return out, nil
}

func (c *CloudRuntime) checkSaltNodes(ctx context.Context, app, actor string, hosts []string) (document, error) {
	ping, err := c.saltRequest(ctx, app, actor, document{"fun": "test.ping", "client": "local", "tgt_type": "list", "tgt": hosts}, 10*time.Second)
	if err != nil {
		return nil, err
	}
	entries := ping.objects("return")
	if len(entries) != 1 {
		return nil, modelError("原 IaC 提供方的主机检测格式无效")
	}
	for _, host := range hosts {
		if entries[0][host] != true {
			return nil, modelError("部分授权主机无法接通")
		}
	}
	masters := objectField(ping, "masterIds")
	if masters == nil {
		return nil, modelError("原 IaC 提供方未返回主控路由")
	}
	return masters, nil
}

func (c *CloudRuntime) runSaltCommand(ctx context.Context, app, actor string, hosts []string, command, executionUser, seconds string, masters document) (document, error) {
	pack := document{"fun": "cmd.run", "client": "local", "tgt_type": "list", "tgt": hosts,
		"arg": []string{command, "timeout=" + seconds, "runas=" + executionUser}, "hostsPIP": masters}
	data, err := c.saltRequest(ctx, app, actor, pack, 110*time.Second)
	if err != nil {
		return nil, err
	}
	output := data.objects("return")
	if len(output) != 1 {
		return nil, modelError("原 IaC 提供方未确认执行结果")
	}
	actual := make(document, len(hosts))
	for _, host := range hosts {
		entry, returned := output[0][host]
		if !returned {
			return nil, modelError("原 IaC 提供方未确认全部主机结果")
		}
		actual[host] = entry
	}
	return actual, nil
}

func (c *CloudRuntime) saltRequest(ctx context.Context, app, actor string, body document, timeout time.Duration) (document, error) {
	return c.saltOperation(ctx, app, actor, c.catalog.SaltAPIKey, body, timeout)
}

type runtimeOperationRejected string

func (e runtimeOperationRejected) Error() string { return string(e) }

func (c *CloudRuntime) saltOperation(ctx context.Context, app, actor, operation string, body any, timeout time.Duration) (document, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, modelError("原 IaC 请求格式无效")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("appid", app)
	if actor != "" {
		req.Header.Set("userid", actor)
	}
	req.Header.Set("appkey", operation)
	client := *c.client
	client.Timeout = timeout
	res, err := client.Do(req)
	if err != nil {
		return nil, modelError("原 IaC 提供方未确认请求，请查询实际执行状态")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		switch res.StatusCode {
		case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusUnprocessableEntity:
			return nil, runtimeOperationRejected("原 IaC 提供方拒绝请求")
		default:
			return nil, modelError("原 IaC 提供方拒绝请求")
		}
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, (2<<20)+1))
	if err != nil || len(raw) > 2<<20 {
		return nil, modelError("原 IaC 提供方响应无效")
	}
	out, err := decodeDocument(raw)
	if err != nil || out == nil {
		return nil, modelError("原 IaC 提供方响应无效")
	}
	if code := out.string("code"); code != "" {
		if code != "200" {
			switch code {
			case "201", "400", "401", "403", "422":
				return nil, runtimeOperationRejected("原 IaC 提供方未接受请求")
			default:
				return nil, modelError("原 IaC 提供方未接受请求")
			}
		}
		out = objectField(out, "data")
	}
	if out == nil {
		return nil, modelError("原 IaC 提供方未返回执行数据")
	}
	return out, nil
}
