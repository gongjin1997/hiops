package legacyappmodel

import (
	"context"
	"database/sql"
	"reflect"
	"slices"
	"strings"
	"time"
)

const modelFilePlugin = "local-model-file"
const modelFilePrefix = "model-send-file:"

func modelFileBinding(environment, app string) string {
	return modelFilePrefix + resourceNetworkID(environment, app)
}

type modelFileStep struct {
	ModelID                    string
	Spec                       document
	Disabled                   bool
	Timeout                    int
	Order                      *ModelFileOrder
	Leases                     map[string]string
	StageAttempt               string
	Signature, Result, Message string
	Observations               map[string]ModelFileObservation
}

// ModelFileClaimAllowed binds the node's target to the immutable private step
// and to its live parent graph in the environment selected by the transport.
func ModelFileClaimAllowed(ctx context.Context, tx *sql.Tx, order ModelFileOrder, host, target string, provider *Provider, credentialKey string, observation bool) (bool, bool, error) {
	if host == "" || target == "" || order.Actor == "" || order.App == "" || order.ModelJob == "" || order.ModelTask == "" || !strings.HasPrefix(order.ID, ModelFileTransportPrefix) || !time.Now().Before(order.Deadline) {
		return false, false, nil
	}
	var locked bool
	if err := tx.QueryRowContext(ctx, "SELECT pg_try_advisory_xact_lock(hashtextextended(current_schema() || ':liveops-appmodel',0))").Scan(&locked); err != nil {
		return false, false, err
	}
	if !locked {
		return false, true, nil
	}
	s := service{credentialKey: credentialKey, provider: provider}
	work, found, err := s.readRuntimeWork(ctx, tx, order.ModelJob, order.App)
	if err != nil || !found {
		return false, false, err
	}
	step, ok := work.fileSteps[order.ModelTask]
	if !ok || step.Disabled || step.Result != "" || step.Order == nil || work.actor != order.Actor || work.action != order.Action ||
		work.fileBinding != modelFileBinding(order.Environment, order.App) || work.fileRules[order.Registration] != order.Binding || work.fileApproval != order.RiskApproval ||
		step.Leases[host] != target || !slices.Contains(order.Hosts, host) {
		return false, false, nil
	}
	expected := *step.Order
	if !expected.Deadline.Equal(order.Deadline) {
		return false, false, nil
	}
	expected.Deadline = order.Deadline
	if !reflect.DeepEqual(expected, order) {
		return false, false, nil
	}
	allowed, paused, err := s.modelFileGraphAllowed(ctx, tx, work, order)
	if err == nil && paused && observation {
		return true, false, nil
	}
	return allowed, paused, err
}
