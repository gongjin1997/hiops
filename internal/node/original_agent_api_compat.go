package node

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"hiops/internal/node/salt"
	"hiops/internal/node/saltjob"

	"hiops/internal/httpx"
	"hiops/internal/iam"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

func (a originalAgentAPI) fileCommand(w http.ResponseWriter, r *http.Request) {
	var in struct {
		IP        string `json:"ip"`
		Node      string `json:"nodeId"`
		Operation string `json:"operation"`
		Command   string `json:"command"`
		Type      string `json:"type"`
		Sync      *bool  `json:"sync"`
		Timeout   int    `json:"timeOut"`
	}
	if !saltjob.OriginalAgentRequest(w, r, &in) {
		return
	}
	operation := in.Operation
	if operation == "" {
		operation = in.Command
	}
	if in.Command != "" && in.Command != operation || (in.Type != "" && in.Type != "ssh" && in.Type != "local") ||
		(operation != "status" && operation != "managed-files" && operation != "service-status") || in.Timeout < 0 || in.Timeout > 120 {
		saltjob.OriginalAgentResult(w, 422, nil, "文件 API 仅支持已登记的状态和托管文件检查")
		return
	}
	tx, err := a.OriginalAgentTx(r)
	if err != nil {
		saltjob.OriginalAgentFailure(w, err)
		return
	}
	defer tx.Rollback()
	if _, err = iam.LockProjectSession(r, tx, r.Header.Get("userid"), r.PathValue("project"), "admin"); err != nil {
		saltjob.OriginalAgentFailure(w, err)
		return
	}
	target := in.Node
	if target == "" {
		target = in.IP
	}
	node, err := saltjob.ResolveOriginalAgent(r, tx, r.PathValue("project"), target)
	if err != nil {
		saltjob.OriginalAgentFailure(w, err)
		return
	}
	if in.IP != "" && in.IP != node.Address {
		saltjob.OriginalAgentResult(w, 422, nil, "节点地址与当前登记不匹配")
		return
	}
	if err = tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if operation == "status" {
		saltjob.OriginalAgentResult(w, 200, httpx.PortalInput{"nodeId": node.ID, "online": node.Online}, "success")
		a.server.RecordLegacyAudit(r, "legacy.file.status", node.ID)
		return
	}
	if operation == "service-status" {
		id, ok, err := a.server.QueueNodeAction(r, "status", "", "", node.ID)
		if err != nil || !ok {
			saltjob.OriginalAgentResult(w, 409, nil, "节点服务状态动作提交失败")
			return
		}
		saltjob.OriginalAgentResult(w, 200, httpx.PortalInput{"id": id, "status": "queued", "node": node.ID}, "操作已提交")
		a.server.RecordLegacyAudit(r, "legacy.file.service-status", node.ID)
		return
	}
	root := a.server.rootService()
	files, err := root.managedNodeFiles(r.Context(), r.PathValue("project"), node.ID)
	if errors.Is(err, sql.ErrNoRows) {
		saltjob.OriginalAgentResult(w, 404, nil, "当前环境没有该节点的近期文件状态")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	saltjob.OriginalAgentResult(w, 200, httpx.PortalInput{"nodeId": node.ID, "managedFiles": files}, "success")
	a.server.RecordLegacyAudit(r, "legacy.file.managed-files", node.ID)
}

type originalConnectionTarget struct {
	IP   string `json:"ip"`
	Port int    `json:"port"`
}

func originalConnectionTargets(raw []json.RawMessage) ([]originalConnectionTarget, error) {
	if len(raw) == 0 || len(raw) > 16 {
		return nil, &httpx.ReleaseError{Status: 422, Message: "连通性目标数量无效"}
	}
	targets := make([]originalConnectionTarget, 0, len(raw))
	seen := map[originalConnectionTarget]bool{}
	for _, value := range raw {
		var t originalConnectionTarget
		var text string
		if err := json.Unmarshal(value, &text); err == nil {
			host, port, err := net.SplitHostPort(text)
			if err != nil {
				return nil, &httpx.ReleaseError{Status: 422, Message: "目标地址和端口格式无效"}
			}
			t.IP = host
			t.Port, _ = strconv.Atoi(port)
		} else {
			if err := json.Unmarshal(value, &t); err != nil {
				return nil, &httpx.ReleaseError{Status: 422, Message: "目标地址无效"}
			}
		}
		if net.ParseIP(t.IP) == nil || t.Port <= 0 || t.Port > 65535 || seen[t] {
			return nil, &httpx.ReleaseError{Status: 422, Message: "目标地址、端口无效或重复"}
		}
		seen[t] = true
		targets = append(targets, t)
	}
	return targets, nil
}

func (a originalAgentAPI) checkConnection(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Sources []string          `json:"sourceIp"`
		Targets []json.RawMessage `json:"targetIp"`
	}
	if !saltjob.OriginalAgentRequest(w, r, &in) {
		return
	}
	a.checkConnectionPairs(w, r, in.Sources, in.Targets, true, nil)
}

func (a originalAgentAPI) saltRemoteConnection(w http.ResponseWriter, r *http.Request, sources []string, targets []json.RawMessage, allowed map[string]bool) {
	a.checkConnectionPairs(w, r, sources, targets, false, allowed)
}

func (a originalAgentAPI) checkConnectionPairs(w http.ResponseWriter, r *http.Request, sourceIDs []string, targetEntries []json.RawMessage, allowPlatform bool, allowed map[string]bool) {
	if len(sourceIDs) == 0 || len(sourceIDs) > 16 {
		saltjob.OriginalAgentResult(w, 422, nil, "连通性来源数量无效")
		return
	}
	targets, err := originalConnectionTargets(targetEntries)
	if err != nil {
		saltjob.OriginalAgentFailure(w, err)
		return
	}
	tx, err := a.OriginalAgentTx(r)
	if err != nil {
		saltjob.OriginalAgentFailure(w, err)
		return
	}
	defer tx.Rollback()
	if _, err = iam.LockProjectSession(r, tx, r.Header.Get("userid"), r.PathValue("project"), "admin"); err != nil {
		saltjob.OriginalAgentFailure(w, err)
		return
	}
	seen := map[string]bool{}
	var sources []saltjob.AgentTarget
	platform := false
	for _, source := range sourceIDs {
		if seen[source] {
			saltjob.OriginalAgentResult(w, 422, nil, "连通性来源重复")
			return
		}
		seen[source] = true
		if allowPlatform && source == "platform" {
			platform = true
			continue
		}
		if allowPlatform && net.ParseIP(source) == nil {
			saltjob.OriginalAgentResult(w, 422, nil, "来源须为已登记节点地址")
			return
		}
		node, err := saltjob.ResolveOriginalAgent(r, tx, r.PathValue("project"), source)
		if err != nil {
			saltjob.OriginalAgentFailure(w, err)
			return
		}
		if len(allowed) != 0 && !allowed[node.ID] {
			saltjob.OriginalAgentResult(w, 403, nil, "来源不属于此令牌的节点范围")
			return
		}
		sources = append(sources, node)
	}
	if err = tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	bound := make([]registeredAgentMaster, len(targets))
	if platform {
		for i, target := range targets {
			bound[i], err = a.registeredMaster(r.Context(), target)
			if err != nil {
				saltjob.OriginalAgentFailure(w, err)
				return
			}
		}
	}
	if len(sources)*len(targets) > 8 {
		saltjob.OriginalAgentResult(w, 422, nil, "单次请求最多检查八条登记节点连接")
		return
	}
	probeSvc := a.server.peerProbeService()
	results := []httpx.PortalInput{}
	ids := []string{}
	pending := map[string]httpx.PortalInput{}
	for _, node := range sources {
		targetResults := make([]httpx.PortalInput, 0, len(targets))
		for _, target := range targets {
			item := httpx.PortalInput{"targetIp": target.IP, "port": target.Port, "code": 3, "msg": "无该节点到目标的登记探测回执"}
			id, err := probeSvc.QueueOriginalProbe(r, node.ID, node.Address, node.Online, target.IP, target.Port)
			if err != nil {
				saltjob.OriginalAgentFailure(w, err)
				return
			}
			if id != "" {
				item["id"], item["status"], item["msg"] = id, "queued", "等待源节点回执"
				ids = append(ids, id)
				pending[id] = item
			}
			targetResults = append(targetResults, item)
		}
		results = append(results, httpx.PortalInput{"sourceIp": node.Address, "code": 3,
			"msg": "节点连接结果", "targetResult": targetResults})
	}
	observedPeers, err := probeSvc.WaitOriginalProbes(r, ids)
	if err != nil {
		saltjob.OriginalAgentFailure(w, err)
		return
	}
	for id, status := range observedPeers {
		item := pending[id]
		item["status"] = status
		switch status {
		case "reachable":
			item["code"], item["msg"] = 0, "success"
		case "unreachable":
			item["code"], item["msg"] = 1, "源节点连接目标端口失败"
		case "refused":
			item["code"], item["msg"] = 3, "源节点没有对应本地连接许可"
		case "expired":
			item["code"], item["msg"] = 3, "源节点回执已过期"
		}
	}
	for _, row := range results {
		for _, item := range row["targetResult"].([]httpx.PortalInput) {
			if item["code"] == 0 {
				row["code"] = 0
				break
			}
		}
	}

	if platform {
		ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		defer cancel()
		observed := []httpx.PortalInput{}
		for i, master := range bound {
			ok, err := salt.ProbeRegisteredMaster(ctx, a.server.DB, r.PathValue("project"), a.server.CredentialKey, master.id, master.revision)
			if errors.Is(err, sql.ErrNoRows) {
				saltjob.OriginalAgentResult(w, 409, nil, "当前主节点登记已变更")
				return
			}
			if err != nil {
				saltjob.OriginalAgentFailure(w, err)
				return
			}
			code, message := 1, "已登记主节点连接失败"
			if ok {
				code, message = 0, "success"
			}
			observed = append(observed, httpx.PortalInput{"targetIp": targets[i].IP, "port": targets[i].Port, "code": code, "msg": message})
		}
		results = append(results, httpx.PortalInput{"sourceIp": "platform", "targetResult": observed})
	}
	var output []httpx.PortalInput
	for _, row := range results {
		if row["sourceIp"] == "platform" {
			output = append(output, row)
			continue
		}
		for _, item := range row["targetResult"].([]httpx.PortalInput) {
			item["sourceIp"] = row["sourceIp"]
			item["target"] = net.JoinHostPort(item["targetIp"].(string), strconv.Itoa(item["port"].(int)))
			output = append(output, item)
		}
	}
	saltjob.OriginalAgentResult(w, 200, output, "success")
	a.server.RecordLegacyAudit(r, "legacy.connection.registered", strconv.Itoa(len(targets)))
}

type registeredAgentMaster struct{ id, revision int64 }

func (a originalAgentAPI) registeredMaster(ctx context.Context, target originalConnectionTarget) (registeredAgentMaster, error) {
	rows, err := a.server.DB.QueryContext(ctx, `SELECT id,revision,endpoint FROM node_salt_masters
 WHERE address=$1::inet ORDER BY id LIMIT 32`, target.IP)
	if err != nil {
		return registeredAgentMaster{}, err
	}
	defer rows.Close()
	var found registeredAgentMaster
	for rows.Next() {
		var record registeredAgentMaster
		var endpoint string
		if err := rows.Scan(&record.id, &record.revision, &endpoint); err != nil {
			return registeredAgentMaster{}, err
		}
		address, err := url.Parse(endpoint)
		if err != nil {
			continue
		}
		port := address.Port()
		if port == "" && address.Scheme == "https" {
			port = "443"
		}
		if port == "" && address.Scheme == "http" {
			port = "80"
		}
		if port != strconv.Itoa(target.Port) {
			continue
		}
		if found.id != 0 {
			return registeredAgentMaster{}, &httpx.ReleaseError{Status: 409, Message: "目标主节点和端口的绑定不唯一"}
		}
		found = record
	}
	if err := rows.Err(); err != nil {
		return registeredAgentMaster{}, err
	}
	if found.id == 0 {
		return registeredAgentMaster{}, &httpx.ReleaseError{Status: 404, Message: "目标不是本环境已登记的主节点服务"}
	}
	return found, nil
}
