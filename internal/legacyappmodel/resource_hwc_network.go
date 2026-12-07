package legacyappmodel

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"
)

func (s service) openHWCNetwork(ctx context.Context, app string, order, task, network, account document) error {
	cloud := s.provider.cloudRuntime
	stage := network.string("status")
	if stage == "ready" {
		return s.finishHWCNetwork(ctx, order, task, network, "ready", "VPC 与子网均已确认，等待 ECS 申请")
	}
	if stage != "reserved" && stage != "subnet-reserved" {
		return nil
	}
	token, err := s.cloudTokenForAccount(ctx, app, account)
	if err != nil {
		return nil
	}
	if stage == "reserved" {
		claimed, err := s.claimHWCNetworkStage(ctx, order, network, "reserved", "dispatching")
		if err != nil || !claimed {
			return err
		}
		data, err := cloud.hwcRequest(ctx, account, token, cloud.catalog.HWCVPCKey, order,
			document{"vpc": document{"name": network["vpcName"], "description": "liveops create createVPCByHWC.", "cidr": network["cidr_vpc"]}})
		vpc := objectField(data, "vpc")
		if err != nil || !validCloudComputeID(vpc.string("id")) {
			return s.finishHWCNetwork(ctx, order, task, network, "unconfirmed", "未获得 VPC 的有效回执")
		}
		network["vpcid"], network["status"] = vpc["id"], "subnet-reserved"
		if name := vpc.string("name"); name != "" {
			network["vpcName"] = name
		}
		if err := s.saveHWCNetworkReceipt(ctx, network); err != nil {
			return err
		}
	}
	claimed, err := s.claimHWCNetworkStage(ctx, order, network, "subnet-reserved", "dispatching-subnet")
	if err != nil || !claimed {
		return err
	}
	data, err := cloud.hwcRequest(ctx, account, token, cloud.catalog.HWCSubnetKey, order,
		document{"subnet": document{
			"name": network["subNetName"], "vpc_id": network["vpcid"], "gateway_ip": network["gateway_ip"], "cidr": network["cidr_subNet"],
			"enable_dhcp": true, "dnsList": []string{"100.125.1.250", "100.125.129.250"},
		}})
	subnet := objectField(data, "subnet")
	if err != nil || !validCloudComputeID(subnet.string("id")) {
		return s.finishHWCNetwork(ctx, order, task, network, "unconfirmed", "未获得子网的有效回执，已保存 VPC 标识")
	}
	network["subNetId"], network["neutron_subnet_id"], network["netWorkId"] = subnet["id"], subnet["neutron_subnet_id"], subnet["neutron_network_id"]
	if name := subnet.string("name"); name != "" {
		network["subNetName"] = name
	}
	return s.finishHWCNetwork(ctx, order, task, network, "ready", "VPC 与子网均已确认，等待 ECS 申请")
}

func (s service) claimHWCNetworkStage(ctx context.Context, order, network document, previous, next string) (bool, error) {
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE liveops_deployment_doc SET payload=payload || jsonb_build_object(
 'status',$5::text,'dispatchTime',$6::text) WHERE family=$1 AND id=$2 AND payload->>'appId'=$3 AND payload->>'status'=$4
 AND EXISTS (SELECT 1 FROM liveops_deployment_doc o WHERE o.family=$7 AND o.id=$8 AND o.payload->>'appId'=$3
 AND o.payload->>'networkId'=$2 AND o.payload->>'status'='running' AND o.payload->>'providerPhase'='network')`,
		resourceNetworkFamily, network.string("id"), network.string("appId"), previous, next, time.Now().UTC().Format(time.RFC3339Nano),
		resourceOrderFamily, order.string("id"))
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	if err != nil || count != 1 {
		return false, err
	}
	return true, tx.Commit()
}

func (s service) resumeHWCNetwork(ctx context.Context, app, id string) error {
	if s.provider == nil || s.provider.cloudRuntime == nil {
		return nil
	}
	cloud := s.provider.cloudRuntime
	if cloud.catalog.HWCVPCKey == "" || cloud.catalog.HWCSubnetKey == "" {
		return nil
	}
	var orderRaw, taskRaw, networkRaw []byte
	err := s.db.QueryRowContext(ctx, `SELECT o.payload,t.payload,n.payload FROM liveops_deployment_doc o
JOIN liveops_deployment_doc t ON t.family=$2 AND t.id=$6 AND t.payload->>'appId'=$5 AND t.payload->>'opsId'=o.id AND t.payload->>'taskType'='createEC2'
JOIN liveops_deployment_doc n ON n.family=$3 AND n.id=o.payload->>'networkId' AND n.payload->>'appId'=$5
WHERE o.family=$1 AND o.id=$4 AND o.payload->>'appId'=$5 AND o.payload->>'status'='running' AND o.payload->>'executor'=$7
 AND o.payload->>'providerPhase'='network' AND n.payload->>'status' IN ('reserved','subnet-reserved','ready')`,
		resourceOrderFamily, resourceTaskFamily, resourceNetworkFamily, id, app, resourceNetworkID(id, "createEC2"), hwcResourceExecutor).Scan(&orderRaw, &taskRaw, &networkRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	order, err := decodeDocument(orderRaw)
	if err != nil {
		return err
	}
	task, err := decodeDocument(taskRaw)
	if err != nil {
		return err
	}
	network, err := decodeDocument(networkRaw)
	if err != nil {
		return err
	}
	if order.string("cloudAccountId") != cloud.catalog.OrderAccountID || order.string("hwProjectIdByOp") != cloud.catalog.HWCProject ||
		order.string("regionByOp") != cloud.catalog.HWCRegion {
		return modelError("开通服务的云操作账号、项目或区域设置已变化")
	}
	account, err := s.readOwnedCloudConnection(ctx, app, cloud.catalog.OrderAccountID)
	if err != nil {
		return err
	}
	return s.openHWCNetwork(ctx, app, order, task, network, account)
}

func (c *CloudRuntime) hwcRequest(ctx context.Context, account document, token, operation string, order, body document, jobID ...string) (document, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, modelError("云资源开通请求无效")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", token)
	req.Header.Set("appkey", operation)
	req.Header.Set("appid", account.string("project"))
	req.Header.Set("userid", "createVPCByHWC")
	req.Header.Set("hwProjectId", order.string("hwProjectIdByOp"))
	req.Header.Set("regions", order.string("regionByOp"))
	if len(jobID) == 1 && jobID[0] != "" {
		req.Header.Set("jobId", jobID[0])
	}
	res, err := c.client.Do(req)
	if err != nil {
		return nil, modelError("云资源开通请求未获确认")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, modelError("云资源开通请求未获确认")
	}
	raw, err = io.ReadAll(io.LimitReader(res.Body, (256<<10)+1))
	if err != nil || len(raw) > 256<<10 {
		return nil, modelError("云资源开通提供方回执无效")
	}
	response, err := decodeDocument(raw)
	if err != nil || response == nil {
		return nil, modelError("云资源开通提供方回执无效")
	}
	if code := response.string("code"); code != "" {
		if code != "200" {
			return nil, modelError("云资源提供方拒绝请求")
		}
		response = objectField(response, "data")
	}
	if response == nil || response.string("success") == "false" {
		return nil, modelError("云资源提供方未确认操作")
	}
	return response, nil
}

func (s service) saveHWCNetworkReceipt(ctx context.Context, network document) error {
	persist, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(persist, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := saveDocument(persist, tx, resourceNetworkFamily, network.string("id"), network); err != nil {
		return err
	}
	return tx.Commit()
}

func (s service) finishHWCNetwork(ctx context.Context, order, task, network document, status, text string) error {
	now := time.Now().Format(timeFormat)
	order["lastUpdateTime"], task["lastUpdateTime"], network["lastUpdateTime"] = now, now, now
	network["status"] = status
	order["execLogs"] = []document{{"name": "network", "time": now, "msg": text}}
	if status == "ready" {
		order["hwVpcId"], order["hwSubNetId"] = network["vpcid"], network["subNetId"]
		order["providerPhase"], task["providerPhase"] = "requires-ecs", "requires-ecs"
		subnet := document{"subNetId": network["subNetId"], "subNetName": network["subNetName"],
			"neutron_subnet_id": network["neutron_subnet_id"], "netWorkId": network["netWorkId"]}
		network["subNet"] = []document{subnet}
		task["execBody"] = document{"vpcid": network["vpcid"], "vpcName": network["vpcName"], "subNet": []document{subnet}}
	} else {
		order["status"], task["status"] = status, status
		order["providerPhase"], task["providerPhase"] = "network", "network"
		if network.string("vpcid") != "" {
			order["hwVpcId"] = network["vpcid"]
		}
	}
	persist, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	defer cancel()
	tx, err := s.lockWrites(persist)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	current, err := findDocument(persist, tx, resourceOrderFamily, order.string("id"), "id", order.string("appId"), false)
	if err != nil {
		return err
	}
	stopped := current.string("status") == "stop" && current.string("stopScope") == "scheduler"
	if (!stopped && current.string("status") != "running") || current.string("providerPhase") != "network" {
		return nil
	}
	if stopped {
		paused := order.string("providerPhase")
		if status != "ready" {
			paused = "network-unconfirmed"
		}
		order["status"], order["stopScope"], order["pausedPhase"], order["endTime"] = "stop", "scheduler", paused, current["endTime"]
		order["lastUpdateBy"] = current["lastUpdateBy"]
	}
	if stamp := current.string("workerCheckedAt"); stamp != "" {
		order["workerCheckedAt"] = stamp
	}
	for _, item := range []struct {
		family, id string
		body       document
	}{
		{resourceNetworkFamily, network.string("id"), network},
		{resourceTaskFamily, task.string("taskId"), task},
		{resourceOrderFamily, order.string("id"), order},
	} {
		if err := saveDocument(persist, tx, item.family, item.id, item.body); err != nil {
			return err
		}
	}
	return tx.Commit()
}
