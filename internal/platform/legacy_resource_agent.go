package platform

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"os"

	"liveops/internal/legacyappmodel"
)

type resourceNodeBinding struct {
	Environment string `json:"environment"`
	AppID       string `json:"appId"`
	InstanceID  string `json:"instanceId"`
	NodeID      string `json:"nodeId"`
}

func (s *Server) resourceAgentOperation() legacyappmodel.ResourceAgentOperation {
	config := os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_NODE_BINDINGS")
	bindings := map[string]string{}
	ownerByNode := map[string]string{}
	if config != "" {
		var configs []resourceNodeBinding
		if len(config) > 1<<20 || json.Unmarshal([]byte(config), &configs) != nil || len(configs) > 10000 {
			return nil
		}
		for _, binding := range configs {
			if !validReleaseText(binding.Environment, 128) || !validReleaseText(binding.AppID, 128) ||
				!validReleaseText(binding.InstanceID, 128) || !validReleaseText(binding.NodeID, 128) {
				return nil
			}
			if binding.Environment != s.legacyProject() || binding.AppID != s.legacyAppID() {
				continue
			}
			if bindings[binding.InstanceID] != "" && bindings[binding.InstanceID] != binding.NodeID {
				return nil
			}
			if occupied := ownerByNode[binding.NodeID]; occupied != "" && occupied != binding.InstanceID {
				return nil
			}
			bindings[binding.InstanceID] = binding.NodeID
			ownerByNode[binding.NodeID] = binding.InstanceID
		}
	}
	return func(ctx context.Context, input legacyappmodel.ResourceAgentWork) (legacyappmodel.ResourceAgentReceipt, error) {
		return s.runResourceAgentOperation(ctx, bindings, input)
	}
}

func (s *Server) runResourceAgentOperation(ctx context.Context, nodes map[string]string, input legacyappmodel.ResourceAgentWork) (legacyappmodel.ResourceAgentReceipt, error) {
	base := legacyappmodel.ResourceAgentReceipt{}
	project, app := s.legacyProject(), s.legacyAppID()
	if input.AppID != app || !validReleaseText(input.Actor, 128) || !validReleaseText(input.OrderID, 128) ||
		!validReleaseText(input.TaskID, 128) || !validReleaseText(input.InstanceID, 128) ||
		input.Attempt < 1 || input.Action != "start" && input.Action != "status" {
		return base, errors.New("资源作业的受信节点请求无效")
	}
	root := s.platformServer()
	nodeID := nodes[input.InstanceID]
	host, address := "", ""
	if nodeID == "" || input.HostName != "" || input.Address != "" {
		ip, err := netip.ParseAddr(input.Address)
		if input.HostName == "" || !validReleaseText(input.HostName, 255) || err != nil {
			base.Status = "waiting-node"
			return base, nil
		}
		host, address = input.HostName, ip.String()
	}
	var resolved string
	err := root.DB.QueryRowContext(ctx, `
SELECT CASE WHEN count(*)=1 THEN min(id) ELSE '' END FROM nodes
 WHERE project_id=$1 AND disabled_at IS NULL AND token_hash<>''
 AND (($2<>'' AND id=$2 AND ($3='' OR (name=$3 AND coalesce(address,'')=$4)))
   OR ($2='' AND name=$3 AND coalesce(address,'')=$4))`,
		project, nodeID, host, address).Scan(&resolved)
	if err != nil {
		return base, err
	}
	if resolved == "" {
		base.Status = "waiting-node"
		return base, nil
	}
	base.NodeID = resolved
	if input.ExpectedNodeID != "" && input.ExpectedNodeID != resolved {
		base.Status = "binding-changed"
		return base, nil
	}
	id := legacyappmodel.ResourceAgentWorkID(project, input)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "/", nil)
	if err != nil {
		return base, err
	}
	req.SetPathValue("project", project)
	req.Header.Set("ops-appid", app)
	req.Header.Set("userid", input.Actor)
	jobID, matched, err := s.queueCorrelatedNodeAction(req, input.Action, "", "", resolved, id)
	switch {
	case errors.Is(err, errNodeLifecycleAuthority):
		base.Status = "waiting-approval"
		return base, nil
	case errors.Is(err, errNodeLifecycleBusy):
		base.Status = "waiting-node-job"
		return base, nil
	case errors.Is(err, errNodeLifecycleChanged):
		base.Status = "binding-changed"
		return base, nil
	case err != nil:
		return base, err
	case !matched:
		base.Status = "waiting-node"
		return base, nil
	}
	err = root.DB.QueryRowContext(ctx, `
SELECT work.status,coalesce(work.observed_state,''),work.target_name,work.target_address FROM relay_node_lifecycle work JOIN nodes node ON node.id=work.node_id
 WHERE work.id=$1 AND work.project_id=$2 AND work.node_id=$3 AND work.application=$4 AND work.action=$5
 AND work.installed_task_id IS NULL
 AND node.project_id=work.project_id AND node.disabled_at IS NULL AND node.environment=work.environment
 AND node.name=work.target_name AND coalesce(node.address,'')=work.target_address AND node.token_hash=work.target_token_hash`,
		jobID, project, resolved, app, input.Action).Scan(&base.Status, &base.State, &base.HostName, &base.Address)
	if errors.Is(err, sql.ErrNoRows) {
		base.Status = "binding-changed"
		return base, nil
	}
	if err != nil {
		return base, err
	}
	base.WorkID = jobID
	return base, nil
}
