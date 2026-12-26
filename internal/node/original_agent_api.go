package node

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"

	"hiops/internal/agentproto"
	"hiops/internal/httpx"
	"hiops/internal/iam"
)

const (
	originalFileCommand = httpx.LegacyPrefix + "/opsFile/api/fileManager/execCommand"
	originalConnection  = httpx.LegacyPrefix + "/foundation/api/test/connection"
)

func (s *Service) RegisterOriginalAgentAPI(mux *http.ServeMux, access func(http.Handler) http.Handler) {
	mux.Handle("POST "+originalFileCommand, access(http.HandlerFunc(s.fileCommand)))
	mux.Handle("POST "+originalConnection, access(http.HandlerFunc(s.checkConnection)))
}

func (s *Service) fileCommand(w http.ResponseWriter, r *http.Request) {
	var in struct {
		IP        string `json:"ip"`
		Node      string `json:"nodeId"`
		Operation string `json:"operation"`
		Command   string `json:"command"`
		Type      string `json:"type"`
		Sync      *bool  `json:"sync"`
		Timeout   int    `json:"timeOut"`
	}
	if !originalAgentRequest(w, r, &in) {
		return
	}
	operation := in.Operation
	if operation == "" {
		operation = in.Command
	}
	if in.Command != "" && in.Command != operation || (in.Type != "" && in.Type != "ssh" && in.Type != "local") ||
		(operation != "status" && operation != "managed-files" && operation != "service-status") || in.Timeout < 0 || in.Timeout > 120 {
		originalAgentResult(w, 422, nil, "文件 API 仅支持已登记的状态和托管文件检查")
		return
	}
	tx, err := s.originalAgentTx(r)
	if err != nil {
		originalAgentFailure(w, err)
		return
	}
	defer tx.Rollback()
	if _, err = iam.LockProjectSession(r, tx, r.Header.Get("userid"), r.PathValue("project"), "admin"); err != nil {
		originalAgentFailure(w, err)
		return
	}
	target := in.Node
	if target == "" {
		target = in.IP
	}
	node, err := resolveOriginalAgent(r, tx, r.PathValue("project"), target)
	if err != nil {
		originalAgentFailure(w, err)
		return
	}
	if in.IP != "" && in.IP != node.Address {
		originalAgentResult(w, 422, nil, "节点地址与当前登记不匹配")
		return
	}
	if err = tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if operation == "status" {
		originalAgentResult(w, 200, httpx.PortalInput{"nodeId": node.ID, "online": node.Online}, "success")
		s.RecordLegacyAudit(r, "legacy.file.status", node.ID)
		return
	}
	if operation == "service-status" {
		id, ok, err := s.QueueNodeAction(r, "status", "", "", node.ID)
		if err != nil || !ok {
			originalAgentResult(w, 409, nil, "节点服务状态动作提交失败")
			return
		}
		originalAgentResult(w, 200, httpx.PortalInput{"id": id, "status": "queued", "node": node.ID}, "操作已提交")
		s.RecordLegacyAudit(r, "legacy.file.service-status", node.ID)
		return
	}
	root := s.rootService()
	files, err := root.managedNodeFiles(r.Context(), r.PathValue("project"), node.ID)
	if errors.Is(err, sql.ErrNoRows) {
		originalAgentResult(w, 404, nil, "当前环境没有该节点的近期文件状态")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	originalAgentResult(w, 200, httpx.PortalInput{"nodeId": node.ID, "managedFiles": files}, "success")
	s.RecordLegacyAudit(r, "legacy.file.managed-files", node.ID)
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

func (s *Service) checkConnection(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Sources []string          `json:"sourceIp"`
		Targets []json.RawMessage `json:"targetIp"`
	}
	if !originalAgentRequest(w, r, &in) {
		return
	}
	if len(in.Sources) == 0 || len(in.Sources) > 16 {
		originalAgentResult(w, 422, nil, "连通性来源数量无效")
		return
	}
	targets, err := originalConnectionTargets(in.Targets)
	if err != nil {
		originalAgentFailure(w, err)
		return
	}
	tx, err := s.originalAgentTx(r)
	if err != nil {
		originalAgentFailure(w, err)
		return
	}
	defer tx.Rollback()
	if _, err = iam.LockProjectSession(r, tx, r.Header.Get("userid"), r.PathValue("project"), "admin"); err != nil {
		originalAgentFailure(w, err)
		return
	}
	seen := map[string]bool{}
	var sources []agentTarget
	for _, source := range in.Sources {
		if seen[source] {
			originalAgentResult(w, 422, nil, "连通性来源重复")
			return
		}
		seen[source] = true
		if net.ParseIP(source) == nil {
			originalAgentResult(w, 422, nil, "来源须为已登记节点地址")
			return
		}
		node, err := resolveOriginalAgent(r, tx, r.PathValue("project"), source)
		if err != nil {
			originalAgentFailure(w, err)
			return
		}
		sources = append(sources, node)
	}
	if err = tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if len(sources)*len(targets) > 8 {
		originalAgentResult(w, 422, nil, "单次请求最多检查八条登记节点连接")
		return
	}
	probeSvc := s.peerProbeService()
	var output []httpx.PortalInput
	ids := []string{}
	pending := map[string]httpx.PortalInput{}
	for _, node := range sources {
		for _, target := range targets {
			item := httpx.PortalInput{"sourceIp": node.Address, "targetIp": target.IP, "port": target.Port,
				"target": net.JoinHostPort(target.IP, strconv.Itoa(target.Port)), "code": 3, "msg": "无该节点到目标的登记探测回执"}
			id, err := probeSvc.QueueOriginalProbe(r, node.ID, node.Address, node.Online, target.IP, target.Port)
			if err != nil {
				originalAgentFailure(w, err)
				return
			}
			if id != "" {
				item["id"], item["status"], item["msg"] = id, "queued", "等待源节点回执"
				ids = append(ids, id)
				pending[id] = item
			}
			output = append(output, item)
		}
	}
	observedPeers, err := probeSvc.WaitOriginalProbes(r, ids)
	if err != nil {
		originalAgentFailure(w, err)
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
	originalAgentResult(w, 200, output, "success")
	s.RecordLegacyAudit(r, "legacy.connection.registered", strconv.Itoa(len(targets)))
}

type agentTarget struct {
	ID, Name, Address string
	Enabled, Online   bool
}

func resolveOriginalAgent(r *http.Request, tx *sql.Tx, project, target string) (agentTarget, error) {
	node, err := lookupOriginalAgent(r, tx, project, target)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !node.Enabled {
		return agentTarget{}, &httpx.ReleaseError{Status: 404, Message: "当前环境未登记此可用节点"}
	}
	return node, err
}

// validAgentRef accepts one exact node ID, host name or address.
func validAgentRef(ref string) bool {
	return ref != "" && len(ref) <= 253 && !strings.ContainsFunc(ref, func(r rune) bool {
		return r < 0x21 || r == 0x7f || strings.ContainsRune(`*?[],/\;`, r)
	})
}

func lookupOriginalAgent(r *http.Request, tx *sql.Tx, project, target string) (agentTarget, error) {
	if !validAgentRef(target) {
		return agentTarget{}, &httpx.ReleaseError{Status: 422, Message: "节点必须是确切登记编号、主机名或地址"}
	}
	rows, err := tx.QueryContext(r.Context(), `SELECT id,name,coalesce(address,''),disabled_at IS NULL,
 coalesce(last_seen>clock_timestamp()-`+agentproto.OnlineWindowSQL+`,false) FROM node_agents
 WHERE project_id=$1 AND (id=$2 OR name=$2 OR address=$2) ORDER BY id LIMIT 2 FOR SHARE`, project, target)
	if err != nil {
		return agentTarget{}, err
	}
	defer rows.Close()
	var found agentTarget
	for rows.Next() {
		var item agentTarget
		if err := rows.Scan(&item.ID, &item.Name, &item.Address, &item.Enabled, &item.Online); err != nil {
			return agentTarget{}, err
		}
		if found.ID != "" {
			return agentTarget{}, &httpx.ReleaseError{Status: 409, Message: "节点绑定不唯一"}
		}
		found = item
	}
	if err := rows.Err(); err != nil {
		return agentTarget{}, err
	}
	if found.ID == "" {
		return found, sql.ErrNoRows
	}
	return found, nil
}

func originalAgentRequest(w http.ResponseWriter, r *http.Request, value any) bool {
	if httpx.StrictJSON(http.MaxBytesReader(w, r.Body, 64<<10), value) != nil {
		originalAgentResult(w, 422, nil, "请求字段无效或包含未登记的参数")
		return false
	}
	return true
}

func originalAgentResult(w http.ResponseWriter, status int, data any, message string) {
	code := "200"
	if status != 200 {
		code = "201"
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, status, httpx.PortalInput{"status": code, "code": code, "msg": message, "data": data})
}

func originalAgentFailure(w http.ResponseWriter, err error) {
	var problem *httpx.ReleaseError
	if errors.As(err, &problem) {
		originalAgentResult(w, problem.Status, nil, problem.Message)
		return
	}
	httpx.InternalError(w, err)
}

func (s *Service) originalAgentTx(r *http.Request) (*sql.Tx, error) {
	tx, err := s.controlDB().BeginTx(r.Context(), nil)
	if err != nil {
		return nil, err
	}
	if _, err = iam.LockProjectSession(r, tx, r.Header.Get("userid"), r.PathValue("project"), "operator"); err != nil {
		tx.Rollback()
		return nil, err
	}
	return tx, nil
}
