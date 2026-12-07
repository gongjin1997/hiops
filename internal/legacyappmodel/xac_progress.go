package legacyappmodel

import (
	"context"
	"database/sql"
	"strings"
	"unicode/utf8"
)

func redactXACMessage(message, authorization string, inputs []xacTemplateParam) string {
	if authorization != "" {
		message = strings.ReplaceAll(message, authorization, "***")
	}
	for _, input := range inputs {
		if input.Value != "" && strings.Contains(message, input.Value) {
			message = strings.ReplaceAll(message, input.Value, "***")
		}
	}
	// Bound private progress stored with the work. Keep valid UTF-8 and
	// avoid retaining an entire third-party response or task transcript.
	const limit = 16 << 10
	if len(message) > limit {
		message = message[:limit]
		for !utf8.ValidString(message) {
			message = message[:len(message)-1]
		}
		message += "…"
	}
	return message
}

// The public log keeps only stage and status. The original operator or an
// environment administrator can read the bounded site diagnostic from the
// same template-job query while the deployment grant is still in force.
func (s service) addXACProgress(ctx context.Context, tx *sql.Tx, app, actor string, admin bool, job, shape document) error {
	if !supportsXAC(deploymentDriver(job)) || actor == "" || actor != job.string("createBy") && !admin {
		return nil
	}
	w, found, err := s.readRuntimeWork(ctx, tx, job.string("jobId"), app)
	if err != nil || !found || w.xacBinding == "" || w.actor != job.string("createBy") {
		return err
	}
	allowed, err := s.canDeployStack(ctx, tx, actor, w.action, false)
	if err != nil || !allowed {
		return err
	}
	if w.protectedDefaults {
		protected, err := s.canDecryptDeploymentDefaults(ctx, tx, actor)
		if err != nil || !protected {
			return err
		}
	}
	tasks, _ := shape["tasks"].([]document)
	for _, task := range tasks {
		if task.string("taskType") != xacStepType {
			continue
		}
		step, ok := w.stackSteps[task.string("taskId")]
		if !ok || step.Input.XAC == nil {
			continue
		}
		if step.Progress != "" {
			task["providerProgress"] = step.Progress
		}
		if step.Detail != "" {
			task["providerMessage"] = step.Detail
		}
	}
	return nil
}
