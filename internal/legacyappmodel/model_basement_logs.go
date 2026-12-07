package legacyappmodel

import (
	"database/sql"
	"errors"
)

func basementHostIdentities(hosts []document) []document {
	items := make([]document, 0, len(hosts))
	for _, h := range hosts {
		items = append(items, document{"hostName": h["hostName"], "ip": h["ip"]})
	}
	return items
}

func (b *basementRun) saveTask(state, message string) (string, error) {
	stamp := b.now.Format(timeFormat)
	if b.task.string("startDate") == "" || b.task.string("startDate") == "-" {
		b.task["startDate"] = stamp
	}
	if terminalJob(state) {
		b.task["endDate"] = stamp
	} else {
		delete(b.task, "endDate")
	}
	b.task["taskId"], b.task["status"] = b.id, state
	body := document{"stepName": b.task["taskName"], "stepType": "installBasement", "type": b.step.Spec.Role, "message": message}
	if b.step.Spec.Output != "" {
		body["outParam"] = b.step.Spec.Output
	}
	if b.step.Result == "success" {
		body["bussinessType"] = "OK"
	} else if len(b.req.Targets) != 0 && b.step.Spec.Role != "agent" {
		body["bussinessType"] = "check_" + b.step.Spec.Role
	}
	if len(b.req.Targets) != 0 {
		ids := make([]string, 0, len(b.req.Targets))
		for _, t := range b.req.Targets {
			if !t.Existing && !t.InitiallyHealthy {
				ids = append(ids, t.ID)
			}
		}
		body["installTargetIds"] = ids
	}
	if err := storeControlBody(b.task, body); err != nil {
		return "", err
	}
	return state, saveDocument(b.ctx, b.tx, taskFamily, b.id, b.task)
}

func (b *basementRun) hostLogID(t ModelBasementTarget) string {
	return resourceNetworkID("basement-host-log", b.app, b.work.jobID, b.id, t.Name, t.Address)
}

func (b *basementRun) hostTerminalUnlessHealthy(t ModelBasementTarget, state, message string) error {
	log, err := findDocument(b.ctx, b.tx, taskLogFamily, b.hostLogID(t), "logId", b.app, false)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if log != nil && terminalJob(log.string("status")) {
		return nil
	}
	return b.hostLog(t, state, "endLog", message)
}

// Individual node logs keep their own health outcome even when the batch
// cannot report its assets. Repeated checks of the same phase add no entries.
func (b *basementRun) hostLog(t ModelBasementTarget, state, phase, message string) error {
	id, stamp := b.hostLogID(t), b.now.Format(timeFormat)
	log, err := findDocument(b.ctx, b.tx, taskLogFamily, id, "logId", b.app, false)
	if errors.Is(err, sql.ErrNoRows) {
		log = document{"logId": id, "taskId": b.id, "jobId": b.work.jobID, "taskType": "installBasement", "appId": b.app,
			"hostName": t.Name, "hostIp": t.Address, "startDate": stamp}
	} else if err != nil {
		return err
	}
	if log.string("status") == state && log.string("basementPhase") == phase && log.string("message") == message {
		return nil
	}
	entries := log.objects("execResult")
	entries = append(entries, document{"time": stamp, "status": state, "logType": phase, "message": message, "msg": message})
	log["execResult"], log["basementPhase"], log["status"], log["message"] = entries, phase, state, message
	if terminalJob(state) {
		log["endDate"] = stamp
	} else {
		delete(log, "endDate")
	}
	return saveDocument(b.ctx, b.tx, taskLogFamily, id, log)
}
