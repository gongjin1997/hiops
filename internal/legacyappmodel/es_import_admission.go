package legacyappmodel

import (
	"context"
	"database/sql"
	"strings"
)

// admitImportedResourceOrder runs inside the authenticated resource reservation
// transaction. It only releases an existing order with an unambiguous original
// accepted compute receipt for every compute step and a registered local account.
func (s service) admitImportedResourceOrder(ctx context.Context, tx *sql.Tx, app, actor, executor string, order document) error {
	if order.string("esImportState") != esImportPending || s.provider == nil || s.provider.cloudRuntime == nil {
		return nil
	}
	if actor == "" || order.string("status") != "running" && order.string("status") != "create" {
		return nil
	}
	tasks, err := historicalResourceTasks(ctx, tx, app, order.string("id"), "")
	if err != nil || !historicalTaskSequence(executor, tasks) {
		return err
	}
	accepted := 0
	for _, task := range tasks {
		if esImportReceiptFamily(task.string("taskType")) != ec2TaskFamily {
			continue
		}
		provision, account, err := historicalComputeReceipt(ctx, tx, app, order, task)
		if err != nil || account == nil || provision.string("esImportSourceApp") != order.string("esImportSourceApp") {
			return err
		}
		if strings.TrimSpace(task.string("esImportReceiptID")) == "" {
			return nil
		}
		accepted++
	}
	if accepted == 0 {
		return nil
	}
	order["esImportState"], order["lastUpdateBy"] = "accepted", actor
	return saveDocument(ctx, tx, resourceOrderFamily, order.string("id"), order)
}
