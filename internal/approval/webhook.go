package approval

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/keyring"
	"hiops/internal/outbound"
	"hiops/internal/scheduler"
	"hiops/internal/store"
)

const (
	WebhookDeliveryPending   = "pending"
	WebhookDeliveryDelivered = "delivered"
	WebhookDeliveryFailed    = "failed"
	WebhookDeliveryReconcile = "reconcile"

	// KindApprovalWebhook is the unified scheduler kind for approval webhook deliveries (P4-16).
	KindApprovalWebhook = "approval.webhook"

	defaultWebhookMaxAttempts = 5
	defaultWebhookTimeout     = 5 * time.Second
)

// WebhookReconcileSchema extends approval_webhook_deliveries.status to allow 'reconcile'
// ("待核对") when a worker crashes after starting an outbound request (方案 3.8, P4-16).
const WebhookReconcileSchema = `
DO $$
DECLARE
  cname text;
BEGIN
  FOR cname IN
    SELECT conname FROM pg_constraint
    WHERE conrelid = to_regclass('approval_webhook_deliveries')
      AND contype = 'c'
      AND pg_get_constraintdef(oid) LIKE '%status%'
  LOOP
    EXECUTE format('ALTER TABLE approval_webhook_deliveries DROP CONSTRAINT IF EXISTS %I', cname);
  END LOOP;
END $$;
ALTER TABLE approval_webhook_deliveries
  ADD CONSTRAINT approval_webhook_deliveries_status_check
  CHECK (status IN ('pending', 'delivered', 'failed', 'reconcile'));
`

type webhookTaskPayload struct {
	DeliveryID string `json:"deliveryId"`
}

// WebhookDeliverySchema adds encrypted HMAC signing secret storage to approval
// notification channels and creates a dedicated asynchronous delivery ledger
// separate from the approval_notifications in-app inbox (P4-11 audit fix, 方案 6.11).
const WebhookDeliverySchema = `
ALTER TABLE approval_notification_channels ADD COLUMN IF NOT EXISTS secret_enc bytea;

CREATE TABLE IF NOT EXISTS approval_webhook_deliveries(
 id text PRIMARY KEY,
 project_id text NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
 channel_id text NOT NULL DEFAULT '',
 approval_type text NOT NULL CHECK (approval_type IN ('operation_risk','change','checkpoint','resource_request')),
 approval_id text NOT NULL,
 event text NOT NULL,
 target_url text NOT NULL,
 secret_enc bytea,
 payload jsonb NOT NULL DEFAULT '{}'::jsonb,
 status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','delivered','failed')),
 attempts integer NOT NULL DEFAULT 0,
 max_attempts integer NOT NULL DEFAULT 5,
 next_attempt_at timestamptz NOT NULL DEFAULT now(),
 last_status_code integer NOT NULL DEFAULT 0,
 last_error text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now(),
 delivered_at timestamptz
);
CREATE INDEX IF NOT EXISTS approval_webhook_deliveries_due
 ON approval_webhook_deliveries(status, next_attempt_at)
 WHERE status = 'pending';
CREATE INDEX IF NOT EXISTS approval_webhook_deliveries_project
 ON approval_webhook_deliveries(project_id, created_at DESC);
`

// WebhookDeliveryView exposes asynchronous webhook delivery attempts without secret material.
type WebhookDeliveryView struct {
	ID             string     `json:"id"`
	ChannelID      string     `json:"channelId"`
	ApprovalType   string     `json:"approvalType"`
	ApprovalID     string     `json:"approvalId"`
	Event          string     `json:"event"`
	TargetURL      string     `json:"targetUrl"`
	Status         string     `json:"status"`
	Attempts       int        `json:"attempts"`
	MaxAttempts    int        `json:"maxAttempts"`
	NextAttemptAt  time.Time  `json:"nextAttemptAt"`
	LastStatusCode int        `json:"lastStatusCode,omitempty"`
	LastError      string     `json:"lastError,omitempty"`
	CreatedAt      time.Time  `json:"createdAt"`
	UpdatedAt      time.Time  `json:"updatedAt"`
	DeliveredAt    *time.Time `json:"deliveredAt,omitempty"`
}

// WebhookHTTPConfig allows tests to supply a custom transport or resolver while
// production leaves it nil and uses strict objectstore SSRF guards exclusively.
type WebhookHTTPConfig struct {
	ValidateURL func(ctx context.Context, rawURL string) error
	Client      *http.Client
}

// effectiveApprovalCredentialKey requires an explicitly configured 32-byte hex CredentialKey.
// Ephemeral/random fallback master keys are forbidden (Audit Issue 11).
func effectiveApprovalCredentialKey(configured string) (string, error) {
	key := strings.TrimSpace(configured)
	if key == "" {
		return "", errors.New("未配置凭据密钥，请配置 security.credential_key_file / HIOPS_SECURITY_CREDENTIAL_KEY_FILE（64 位十六进制）")
	}
	if err := keyring.ValidateCredentialKey(key); err != nil {
		return "", err
	}
	return key, nil
}

// maskWebhookTargetURL strips query parameters, fragments, and userinfo from webhook URLs
// so read-only roles cannot extract embedded webhook tokens (Audit §4.1b).
func maskWebhookTargetURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return trimmed
	}
	u.User = nil
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	return u.String()
}

func (s *Service) canReadUnmaskedWebhookTarget(r *http.Request, project string, actor httpx.Actor) bool {
	if actor.Role == "admin" {
		return true
	}
	dec, err := iam.Evaluate(r.Context(), s.DB, iam.AuthzRequest{
		SubjectType: iam.RequestSubjectType(r.Context()),
		SubjectID:   actor.ID,
		Permission:  perm.PermEnvPolicyWrite,
		ScopeType:   perm.ScopeEnvironment,
		EnvID:       project,
	})
	return err == nil && dec.Allowed
}

func webhookChannelSecretOwner(channelID string) string {
	return "approval-webhook-channel:" + channelID
}

func generateWebhookSecret() (string, error) {
	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf[:]), nil
}

var approvalWebhookPurpose = outbound.Purpose{
	Name:         "approval-webhook",
	UserSupplied: true,
}

func (s *Service) validateWebhookURL(ctx context.Context, rawURL string) error {
	if s.WebhookHTTP != nil && s.WebhookHTTP.ValidateURL != nil {
		return s.WebhookHTTP.ValidateURL(ctx, rawURL)
	}
	return outbound.CheckPurposeURL(ctx, nil, approvalWebhookPurpose, rawURL)
}

func (s *Service) webhookHTTPClient() *http.Client {
	if s.WebhookHTTP != nil && s.WebhookHTTP.Client != nil {
		return s.WebhookHTTP.Client
	}
	// Purpose-scoped strict outbound client (UserSupplied: always strict, dial-time IP check, no redirects).
	return outbound.NewClient(nil, approvalWebhookPurpose, defaultWebhookTimeout, outbound.WithDisableKeepAlives(true))
}

func webhookRetryBackoff(attempts int) time.Duration {
	switch attempts {
	case 1:
		return 5 * time.Second
	case 2:
		return 30 * time.Second
	case 3:
		return 2 * time.Minute
	case 4:
		return 10 * time.Minute
	default:
		return 30 * time.Minute
	}
}

// enqueueWebhookDeliveriesTx records pending webhook deliveries inside the same
// database transaction as the approval action so HTTP requests never block on
// external targets and failures are durably tracked and retried asynchronously.
func (s *Service) enqueueWebhookDeliveriesTx(ctx context.Context, tx *sql.Tx, project, aType, aID, event, title, message string) error {
	rows, err := tx.QueryContext(ctx, `
SELECT id, target, secret_enc
FROM approval_notification_channels
WHERE project_id=$1 AND kind='webhook' AND enabled=true AND target<>''`, project)
	if err != nil {
		return err
	}
	type targetRow struct {
		id        string
		target    string
		secretEnc []byte
	}
	var targets []targetRow
	for rows.Next() {
		var row targetRow
		if err := rows.Scan(&row.id, &row.target, &row.secretEnc); err != nil {
			rows.Close()
			return err
		}
		targets = append(targets, row)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if len(targets) == 0 {
		return nil
	}

	payload, err := json.Marshal(map[string]any{
		"project":      project,
		"approvalType": aType,
		"approvalId":   aID,
		"event":        event,
		"title":        title,
		"message":      message,
		"at":           time.Now().UTC().Truncate(time.Second).Format(time.RFC3339),
	})
	if err != nil {
		return err
	}
	for _, t := range targets {
		deliveryID := "awhd-" + store.UID()[:16]
		if _, err := tx.ExecContext(ctx, `
INSERT INTO approval_webhook_deliveries
 (id, project_id, channel_id, approval_type, approval_id, event, target_url, secret_enc, payload, status, attempts, max_attempts, next_attempt_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9::jsonb,$10,0,$11,clock_timestamp())`,
			deliveryID, project, t.id, aType, aID, event, t.target, t.secretEnc, string(payload),
			WebhookDeliveryPending, defaultWebhookMaxAttempts); err != nil {
			return err
		}
		if _, _, err := scheduler.Enqueue(ctx, tx, scheduler.EnqueueInput{
			Kind:      KindApprovalWebhook,
			Env:       project,
			DedupeKey: deliveryID,
			Payload:   webhookTaskPayload{DeliveryID: deliveryID},
		}); err != nil {
			return err
		}
	}
	return nil
}

// ProducePendingWebhookDeliveries scans due pending webhook rows and ensures
// each has an active task in scheduler_tasks (covering direct DB rows or manual retries).
func ProducePendingWebhookDeliveries(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, `SELECT id, project_id
FROM approval_webhook_deliveries
WHERE status=$1 AND next_attempt_at <= clock_timestamp()
ORDER BY next_attempt_at ASC, id ASC
LIMIT 200`, WebhookDeliveryPending)
	if err != nil {
		return err
	}
	type dueRow struct {
		id      string
		project string
	}
	var due []dueRow
	for rows.Next() {
		var r dueRow
		if err := rows.Scan(&r.id, &r.project); err != nil {
			rows.Close()
			return err
		}
		due = append(due, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	for _, r := range due {
		_, created, err := scheduler.Enqueue(ctx, db, scheduler.EnqueueInput{
			Kind:      KindApprovalWebhook,
			Env:       r.project,
			DedupeKey: r.id,
			Payload:   webhookTaskPayload{DeliveryID: r.id},
		})
		if err != nil {
			return err
		}
		if !created {
			_, _ = db.ExecContext(ctx, `UPDATE scheduler_tasks
SET run_after=clock_timestamp(), updated_at=clock_timestamp()
WHERE kind=$1 AND env=$2 AND dedupe_key=$3 AND state='queued' AND run_after > clock_timestamp()`,
				KindApprovalWebhook, r.project, r.id)
		}
	}
	return nil
}

// DeliverWebhookTask executes one claimed approval.webhook scheduler task.
// Before sending the outbound HTTP request it commits StartExternal; if an earlier
// worker crashed after StartExternal without recording the result, this attempt
// parks both the delivery and the scheduler task in "reconcile" ("待核对") without
// sending a duplicate webhook request (方案 3.8, P4-16).
func (s *Service) DeliverWebhookTask(ctx context.Context, task *scheduler.Task) error {
	var tp webhookTaskPayload
	if err := json.Unmarshal(task.Payload, &tp); err != nil || strings.TrimSpace(tp.DeliveryID) == "" {
		return task.Fail(ctx, s.DB, errors.New("审批 Webhook 投递任务缺少投递编号"))
	}
	id := strings.TrimSpace(tp.DeliveryID)

	var (
		status      string
		channelID   string
		event       string
		targetURL   string
		secretEnc   []byte
		payload     []byte
		attempts    int
		maxAttempts int
	)
	err := s.DB.QueryRowContext(ctx, `
SELECT status, channel_id, event, target_url, secret_enc, payload, attempts, max_attempts
FROM approval_webhook_deliveries
WHERE id=$1`, id).Scan(&status, &channelID, &event, &targetURL, &secretEnc, &payload, &attempts, &maxAttempts)
	if errors.Is(err, sql.ErrNoRows) || status != WebhookDeliveryPending {
		return task.CompleteDB(ctx, s.DB)
	}
	if err != nil {
		return err
	}

	// An earlier worker recorded an outbound request reference and died before committing the outcome.
	if task.ExternalRef != "" {
		reason := "上次外部投递结果未知（" + task.ExternalRef + "），已转待核对且未重复发送"
		tx, err := s.DB.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, `
UPDATE approval_webhook_deliveries
SET status=$2, last_error=$3, updated_at=clock_timestamp()
WHERE id=$1 AND status=$4`, id, WebhookDeliveryReconcile, reason, WebhookDeliveryPending); err != nil {
			return err
		}
		if err := task.Reconcile(ctx, tx, reason); err != nil {
			return err
		}
		return tx.Commit()
	}

	// Pre-send validation (SSRF check and secret decryption) happens BEFORE StartExternal,
	// so local rejection never looks like an uncertain outbound request.
	req, reqCancel, prepErr := s.prepareWebhookRequest(ctx, id, channelID, event, targetURL, secretEnc, payload)
	if prepErr != nil {
		return s.commitWebhookFailureTx(ctx, task, id, attempts, maxAttempts, 0, prepErr, false)
	}
	defer reqCancel()

	ref := fmt.Sprintf("webhook:%s:try-%d", id, attempts+1)
	if err := task.StartExternal(ctx, s.DB, ref); err != nil {
		return err
	}

	statusCode, deliverErr := s.sendPreparedWebhook(req)
	if deliverErr == nil {
		tx, err := s.DB.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, `
UPDATE approval_webhook_deliveries
SET status=$2, attempts=$3, last_status_code=$4, last_error='', delivered_at=clock_timestamp(), updated_at=clock_timestamp()
WHERE id=$1`, id, WebhookDeliveryDelivered, attempts+1, statusCode); err != nil {
			return err
		}
		if err := task.Complete(ctx, tx); err != nil {
			return err
		}
		return tx.Commit()
	}
	return s.commitWebhookFailureTx(ctx, task, id, attempts, maxAttempts, statusCode, deliverErr, true)
}

func (s *Service) commitWebhookFailureTx(ctx context.Context, task *scheduler.Task, id string, attempts, maxAttempts, statusCode int, cause error, clearExternal bool) error {
	nextAttemptNum := attempts + 1
	errMsg := strings.TrimSpace(cause.Error())
	if len(errMsg) > 500 {
		errMsg = errMsg[:500]
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if nextAttemptNum >= maxAttempts {
		if _, err := tx.ExecContext(ctx, `
UPDATE approval_webhook_deliveries
SET status=$2, attempts=$3, last_status_code=$4, last_error=$5, updated_at=clock_timestamp()
WHERE id=$1`, id, WebhookDeliveryFailed, nextAttemptNum, statusCode, errMsg); err != nil {
			return err
		}
		if err := task.Fail(ctx, tx, cause); err != nil {
			return err
		}
		return tx.Commit()
	}

	backoff := webhookRetryBackoff(nextAttemptNum)
	backoffSec := int(backoff.Seconds())
	if _, err := tx.ExecContext(ctx, `
UPDATE approval_webhook_deliveries
SET status=$2, attempts=$3, last_status_code=$4, last_error=$5,
    next_attempt_at=clock_timestamp()+($6 * interval '1 second'),
    updated_at=clock_timestamp()
WHERE id=$1`, id, WebhookDeliveryPending, nextAttemptNum, statusCode, errMsg, backoffSec); err != nil {
		return err
	}
	if clearExternal {
		if err := task.RetryClearExternal(ctx, tx, backoff, cause); err != nil {
			return err
		}
	} else {
		if err := task.Retry(ctx, tx, backoff, cause); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ProcessPendingWebhookDelivery synchronizes due webhook rows into the unified
// scheduler and claims & executes one due approval.webhook task.
func (s *Service) ProcessPendingWebhookDelivery(ctx context.Context) (bool, error) {
	if err := ProducePendingWebhookDeliveries(ctx, s.DB); err != nil {
		return false, err
	}
	kind := scheduler.Kind{
		Name:         KindApprovalWebhook,
		PollInterval: time.Second,
		Lease:        30 * time.Second,
		PerEnv:       4,
	}
	task, err := scheduler.Claim(ctx, s.DB, kind, "approval-webhook-direct")
	if err != nil || task == nil {
		return false, err
	}
	err = scheduler.Work(ctx, s.DB, task, s.DeliverWebhookTask)
	return true, err
}

func (s *Service) prepareWebhookRequest(ctx context.Context, deliveryID, channelID, event, targetURL string, secretEnc, payload []byte) (*http.Request, context.CancelFunc, error) {
	if err := s.validateWebhookURL(ctx, targetURL); err != nil {
		return nil, nil, fmt.Errorf("Webhook 目标地址被出站安全策略拒绝: %w", err)
	}
	masterKey, err := effectiveApprovalCredentialKey(s.CredentialKey)
	if err != nil {
		return nil, nil, fmt.Errorf("审批 Webhook 凭据密钥配置无效: %w", err)
	}
	if len(secretEnc) == 0 {
		return nil, nil, errors.New("审批 Webhook 缺少加密签名密钥")
	}
	secret, err := keyring.OpenCredential(masterKey, webhookChannelSecretOwner(channelID), secretEnc)
	if err != nil || strings.TrimSpace(secret) == "" {
		return nil, nil, errors.New("无法解密审批 Webhook 签名密钥")
	}

	reqCtx, cancel := context.WithTimeout(ctx, defaultWebhookTimeout)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, targetURL, bytes.NewReader(payload))
	if err != nil {
		cancel()
		return nil, nil, fmt.Errorf("构造 Webhook 请求失败: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hiops-Event", event)
	req.Header.Set("X-Hiops-Delivery", deliveryID)
	req.Header.Set("X-Hiops-Idempotency-Key", deliveryID)
	dateHdr, sigHex := httpx.SignHiopsHMACSHA256(req, payload, secret, time.Now())
	req.Header.Set(httpx.HiopsDateHeader, dateHdr)
	req.Header.Set(httpx.HiopsSignatureHeader, sigHex)
	return req, cancel, nil
}

func (s *Service) sendPreparedWebhook(req *http.Request) (int, error) {
	resp, err := s.webhookHTTPClient().Do(req)
	if err != nil {
		return 0, err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 8<<10))
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("Webhook 接收方返回 HTTP %d", resp.StatusCode)
	}
	return resp.StatusCode, nil
}

// RunWebhookDeliveries runs the background approval webhook delivery worker with
// immediate drain while items are due and 1-second idle polling.
func (s *Service) RunWebhookDeliveries(ctx context.Context) {
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		for {
			if ctx.Err() != nil {
				return
			}
			worked, err := s.ProcessPendingWebhookDelivery(ctx)
			if err != nil {
				log.Printf("hiops: approval webhook delivery worker error: %v", err)
				break
			}
			if !worked {
				break
			}
		}
		timer.Reset(time.Second)
	}
}

func (s *Service) handleListWebhookDeliveries(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "viewer")
	if !ok {
		return
	}
	project := r.PathValue("project")
	unmasked := s.canReadUnmaskedWebhookTarget(r, project, actor)
	statusFilter := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("status")))
	rows, err := s.DB.QueryContext(r.Context(), `
SELECT id, channel_id, approval_type, approval_id, event, target_url, status,
       attempts, max_attempts, next_attempt_at, last_status_code, last_error,
       created_at, updated_at, delivered_at
FROM approval_webhook_deliveries
WHERE project_id=$1 AND ($2='' OR status=$2)
ORDER BY created_at DESC, id
LIMIT 100`, project, statusFilter)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	out := []WebhookDeliveryView{}
	for rows.Next() {
		var v WebhookDeliveryView
		var deliveredAt sql.NullTime
		if err := rows.Scan(&v.ID, &v.ChannelID, &v.ApprovalType, &v.ApprovalID, &v.Event,
			&v.TargetURL, &v.Status, &v.Attempts, &v.MaxAttempts, &v.NextAttemptAt,
			&v.LastStatusCode, &v.LastError, &v.CreatedAt, &v.UpdatedAt, &deliveredAt); err != nil {
			httpx.InternalError(w, err)
			return
		}
		if !unmasked {
			v.TargetURL = maskWebhookTargetURL(v.TargetURL)
		}
		if deliveredAt.Valid {
			t := deliveredAt.Time
			v.DeliveredAt = &t
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
}
