package legacyappmodel

import (
	"net/netip"
	"time"
)

const (
	e4xConfigTask      = "ModifyE4xConfig"
	e4xConfigPhase     = "historical-config-receipt"
	e4xConfigConfirmed = "historical-config-confirmed"
)

// The old listener stores its success in two separate places. Its task
// status alone does not identify a target or distinguish a manual edit
// from the success branch, and its order log alone has no task identity.
func confirmHistoricalE4xConfig(order, task document, tasks []document) bool {
	if task.string("status") != "success" {
		return false
	}
	begun, ok := e4xTimestamp(task.string("startDate"))
	if !ok {
		return false
	}
	ended, ok := e4xTimestamp(task.string("endDate"))
	if !ok || ended.Before(begun) {
		return false
	}
	ping, ok := e4xLogTime(order, "testPing_e4x_ec2", "testPing e4x机器正常!")
	if !ok {
		return false
	}
	change, ok := e4xLogTime(order, "modify_e4x_ec2", "开始替换e4x机器nginx配置成功1!")
	if !ok || ping.Before(begun) || change.Before(ping) || change.After(ended) {
		return false
	}

	var initialized document
	var count int
	for _, prior := range tasks {
		switch prior.string("taskType") {
		case "initEnv":
			initialized = prior
		case e4xConfigTask:
			count++
		}
	}
	if count != 1 || initialized.string("status") != "success" || initialized.string("providerPhase") != "agent-confirmed" {
		return false
	}
	master, edge, _, err := resourceMasterTargets(tasks, initialized, environmentResourceExecutor)
	if err != nil || master == "" || edge == "" || master == edge {
		return false
	}
	edgeHost, masterAddress, ok := e4xLegacyTargets(task)
	if !ok || masterAddress != master {
		return false
	}
	edgeBindings, masterBindings := 0, 0
	for _, row := range initialized.objects("agentNodes") {
		if row.string("phase") != "ready" || row.string("nodeId") == "" || row.string("workId") == "" {
			continue
		}
		switch row.string("address") {
		case edge:
			if row.string("hostName") != edgeHost {
				return false
			}
			edgeBindings++
		case master:
			masterBindings++
		}
	}
	if edgeBindings != 1 || masterBindings != 1 {
		return false
	}
	task["providerPhase"] = e4xConfigConfirmed
	return true
}

func e4xTimestamp(value string) (time.Time, bool) {
	result, err := time.Parse(timeFormat, value)
	return result, err == nil
}

func e4xLogTime(order document, kind, message string) (time.Time, bool) {
	var found document
	for _, log := range order.objects("execLogs") {
		if log.string("type") != kind {
			continue
		}
		if found != nil {
			return time.Time{}, false
		}
		found = log
	}
	if found.string("logText") != message {
		return time.Time{}, false
	}
	return e4xTimestamp(found.string("date"))
}

func e4xLegacyTargets(task document) (edgeHost, master string, ok bool) {
	rows := task.objects("macList")
	if len(rows) == 0 || len(rows) > 100 {
		return "", "", false
	}
	var hasEdge, hasMaster bool
	for _, row := range rows {
		switch row.string("type") {
		case "e4x_ec2":
			edgeHost = row.string("host_name")
			if hasEdge || !validHistoricalEC2ID(edgeHost) {
				return "", "", false
			}
			hasEdge = true
		case "master_ec2":
			ip, err := netip.ParseAddr(row.string("ip_address"))
			if hasMaster || err != nil || ip.Zone() != "" {
				return "", "", false
			}
			master, hasMaster = ip.String(), true
		}
	}
	return edgeHost, master, hasEdge && hasMaster
}
