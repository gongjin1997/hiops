package legacyappmodel

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
)

// This table lives in the installation schema. Two environments may be mapped
// to the same physical cloud account. Keep the claim even if a job is removed.
const ELBCreateReceiptSchema = `CREATE TABLE liveops_elb_resource_owner (
 resource_key text PRIMARY KEY, owner_key text NOT NULL
);`

func (s service) claimELBCreateReceipt(ctx context.Context, tx *sql.Tx, call deploymentStepCall, request pendingELBCreate, id string) (bool, error) {
	scope := s.provider.ELBCreateReceiptScope(call.app, request.Cloud)
	if scope == "" || !validCSBStackReceiptID(id) {
		return false, nil
	}
	resource := []string{scope, string(request.Operation), request.Progress.LoadBalancerID, request.Progress.ListenerID, id}
	owner := []string{s.parameterEnvironment, call.app, call.job, call.task, strconv.Itoa(call.item), call.attempt}
	res, err := tx.ExecContext(ctx, `INSERT INTO liveops_elb_resource_owner(resource_key,owner_key) VALUES($1,$2)
 ON CONFLICT (resource_key) DO UPDATE SET owner_key=EXCLUDED.owner_key
 WHERE liveops_elb_resource_owner.owner_key=EXCLUDED.owner_key`,
		csbStackHash(strings.Join(resource, "\x00")), csbStackHash(strings.Join(owner, "\x00")))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}
