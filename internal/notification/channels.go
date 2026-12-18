package notification

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/lib/pq"
	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/keyring"
	"hiops/internal/notification/channelinput"
	"hiops/internal/store"
)

// Queries always select the latest accepted test, never the latest completion.
// A late response can only update the immutable test ID to which it belongs.
const currentTest = ` LEFT JOIN LATERAL (
 SELECT id,status,message,request_id,created_at,finished_at FROM notification_deliveries
 WHERE channel_id=c.id AND channel_revision=c.revision AND purpose='test'
 ORDER BY seq DESC LIMIT 1
) t ON true `

type storedChannel struct {
	Channel
	urlEnc, signingEnc []byte
}

func lockChannel(ctx context.Context, tx *sql.Tx, id string) (storedChannel, error) {
	var c storedChannel
	err := tx.QueryRowContext(ctx, `SELECT id,revision,kind,enabled,purposes,url_enc,signing_enc
 FROM notification_channels WHERE id=$1 FOR UPDATE`, id).Scan(&c.ID, &c.Revision, &c.Kind, &c.Enabled, pq.Array(&c.Purposes), &c.urlEnc, &c.signingEnc)
	c.HasURL = len(c.urlEnc) > 0
	c.HasSigningSecret = c.Kind != channelinput.KindSMTP && len(c.signingEnc) > 0
	c.HasSMTPPassword = c.Kind == channelinput.KindSMTP && len(c.signingEnc) > 0
	return c, err
}

func populateChannelView(c *storedChannel, rawTarget string) {
	c.HasURL = len(c.urlEnc) > 0
	c.URLHost = channelinput.MaskTarget(c.Kind, rawTarget)
	if c.Kind == channelinput.KindSMTP {
		c.HasSigningSecret = false
		c.HasSMTPPassword = len(c.signingEnc) > 0
		if cfg, ok := channelinput.DecodeSMTPTarget(rawTarget); ok {
			c.SMTPHost = cfg.Host
			c.SMTPPort = cfg.Port
			c.SMTPTLSMode = cfg.TLSMode
			c.SMTPFrom = cfg.From
			c.SMTPTo = append([]string(nil), cfg.To...)
			c.SMTPUsername = cfg.Username
		}
		return
	}
	c.HasSigningSecret = len(c.signingEnc) > 0
	c.HasSMTPPassword = false
}

func (s *Service) openURL(c storedChannel) (string, error) {
	if len(c.urlEnc) == 0 {
		return "", nil
	}
	return keyring.OpenCredential(s.CredentialKey, "notification-url:"+c.ID, c.urlEnc)
}

func (s *Service) save(w http.ResponseWriter, r *http.Request, tx *sql.Tx, actor string) error {
	ctx := r.Context()
	var n channelinput.Normalized
	var c storedChannel
	var err error
	status, action := 201, "notification.channel.create"
	checkTarget := true
	if r.Method == http.MethodPost {
		var in channelinput.CreateChannelRequest
		if !httpx.Decode(w, r, &in) {
			return nil
		}
		n, err = channelinput.ValidateCreate(in)
		c.ID = store.UID()
	} else {
		var in channelinput.UpdateChannelRequest
		if !httpx.Decode(w, r, &in) {
			return nil
		}
		c, err = lockChannel(ctx, tx, r.PathValue("id"))
		if err != nil {
			return err
		}
		if err = channelinput.CheckRevision(in.Revision, c.Revision); err != nil {
			return err
		}
		oldURL, errOpen := s.openURL(c)
		if errOpen != nil {
			return errOpen
		}
		var oldSMTP *channelinput.SMTPConfig
		if c.Kind == channelinput.KindSMTP {
			if cfg, ok := channelinput.DecodeSMTPTarget(oldURL); ok {
				oldSMTP = &cfg
			}
		}
		n, err = channelinput.ValidateUpdate(in, channelinput.Existing{Kind: c.Kind, Revision: c.Revision, URL: oldURL, SMTP: oldSMTP, HasSigningSecret: len(c.signingEnc) > 0})
		status, action = 200, "notification.channel.update"
		if c.Enabled && !n.Enabled {
			action = "notification.channel.disable"
		}
		// A blocked endpoint must never prevent turning the channel off.
		checkTarget = n.Enabled || n.ConnectionChanged || strings.TrimSpace(in.URL) != "" || strings.TrimSpace(in.SMTPHost) != "" || in.SMTPPort != 0
	}
	if err != nil {
		return err
	}
	if n.URL != "" && checkTarget {
		if n.Kind == channelinput.KindSMTP && n.SMTP != nil {
			if _, err = s.checkedSMTPPolicy(ctx, tx, *n.SMTP); err != nil {
				return err
			}
		} else if _, err = s.checkedPolicy(ctx, tx, n.Kind, n.URL); err != nil {
			return err
		}
	}
	if n.URL != "" && (c.urlEnc == nil || n.ConnectionChanged) {
		c.urlEnc, err = keyring.SealCredential(s.CredentialKey, "notification-url:"+c.ID, n.URL)
		if err != nil {
			return err
		}
	}
	if n.SigningSecret != "" {
		c.signingEnc, err = keyring.SealCredential(s.CredentialKey, "notification-signing:"+c.ID, n.SigningSecret)
		if err != nil {
			return err
		}
	} else if n.ClearSigningSecret {
		c.signingEnc = nil
	}

	if n.Purposes == nil {
		n.Purposes = []string{}
	}
	c.Name, c.Kind, c.Enabled, c.Purposes = n.Name, n.Kind, n.Enabled, n.Purposes
	populateChannelView(&c, n.URL)
	// The unique index arbitrates two simultaneous creates or renames.
	// A typed nil []byte can be encoded as an empty bytea. Pass SQL NULL
	// for absent credentials so a robot without signing cannot advertise one.
	var address, signature any
	if c.HasURL {
		address = c.urlEnc
	}
	if len(c.signingEnc) > 0 {
		signature = c.signingEnc
	}
	args := []any{c.ID, n.Name, n.NameKey, n.Kind, n.Enabled, pq.Array(n.Purposes), address, signature}
	query := `INSERT INTO notification_channels(id,name,name_key,kind,enabled,purposes,url_enc,signing_enc)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8) RETURNING revision,updated_at`
	if status == 200 {
		query = `UPDATE notification_channels SET name=$2,name_key=$3,kind=$4,enabled=$5,purposes=$6,url_enc=$7,signing_enc=$8,
 revision=revision+1,updated_at=clock_timestamp() WHERE id=$1 RETURNING revision,updated_at`
	}
	if err = tx.QueryRowContext(ctx, query, args...).Scan(&c.Revision, &c.UpdatedAt); err != nil {
		var pe *pq.Error
		if errors.As(err, &pe) && pe.Code == "23505" && pe.Constraint == "notification_channels_name_key_key" {
			return channelinput.ErrDuplicateName
		}
		return err
	}
	if err = audit.RecordPlatform(ctx, tx, audit.Event{ActorID: actor, Action: action, ResourceType: "notification_channel", ResourceID: c.ID, Detail: map[string]any{"revision": c.Revision, "enabled": c.Enabled, "connectionChanged": n.ConnectionChanged}}); err != nil {
		return err
	}
	httpx.WriteJSON(w, status, c.Channel)
	return nil
}

func (s *Service) list(w http.ResponseWriter, r *http.Request) {
	params, ok := httpx.ReadPageParams(w, r, 200, 200)
	if !ok {
		return
	}
	order := "c.updated_at DESC,c.id"
	switch params.Sort {
	case "name":
		order = "c.name_key,c.id"
	case "-name":
		order = "c.name_key DESC,c.id"
	case "updatedAt":
		order = "c.updated_at,c.id"
	case "", "-updatedAt":
	default:
		httpx.FailField(w, "sort", "请按名称或更新时间排序")
		return
	}
	filter := params.Filters["enabled"]
	if filter != "" && filter != "true" && filter != "false" {
		httpx.FailField(w, "filter[enabled]", "请选择启用或停用")
		return
	}
	ctx := r.Context()
	list := ChannelList{Items: []Channel{}, Capabilities: Capabilities{Kinds: []string{channelinput.KindWebhook, channelinput.KindWeCom, channelinput.KindDingTalk, channelinput.KindFeishu, channelinput.KindSMTP}, Purposes: []string{}}}
	if s.CheckSource != nil {
		list.Capabilities.Purposes = append(list.Capabilities.Purposes, channelinput.PurposeAlert)
	}
	if s.ScheduleSource != nil {
		list.Capabilities.Purposes = append(list.Capabilities.Purposes, channelinput.PurposeTask)
	}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		respondError(w, r, err)
		return
	}
	defer tx.Rollback()
	const where = ` WHERE strpos(c.name_key,$1)>0 AND ($2='' OR c.enabled::text=$2) `
	q := channelinput.NormalizeNameKey(params.Query)
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM notification_channels c"+where, q, filter).Scan(&list.Total); err != nil {
		respondError(w, r, err)
		return
	}
	rows, err := tx.QueryContext(ctx, `SELECT c.id,c.revision,c.name,c.kind,c.enabled,c.purposes,c.url_enc,coalesce(octet_length(c.signing_enc),0)>0,c.updated_at,
 coalesce(t.id,''),coalesce(t.status,''),coalesce(t.message,''),coalesce(t.request_id,''),t.created_at,t.finished_at
 FROM notification_channels c`+currentTest+where+" ORDER BY "+order+" LIMIT $3 OFFSET $4", q, filter, params.PageSize, params.Offset())
	if err != nil {
		respondError(w, r, err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var c storedChannel
		var t TestResult
		var created *time.Time
		var hasSecret bool
		if err = rows.Scan(&c.ID, &c.Revision, &c.Name, &c.Kind, &c.Enabled, pq.Array(&c.Purposes), &c.urlEnc, &hasSecret, &c.UpdatedAt,
			&t.TestID, &t.Status, &t.Message, &t.RequestID, &created, &t.FinishedAt); err != nil {
			respondError(w, r, err)
			return
		}
		if hasSecret {
			c.signingEnc = []byte{1}
		}
		raw, err := s.openURL(c)
		if err != nil {
			respondError(w, r, err)
			return
		}
		populateChannelView(&c, raw)
		if created != nil {
			t.CreatedAt, t.ChannelID, t.Revision = *created, c.ID, c.Revision
			c.LastTest = &t
		}
		list.Items = append(list.Items, c.Channel)
	}
	if err = rows.Err(); err != nil {
		respondError(w, r, err)
		return
	}
	httpx.WriteJSON(w, 200, list)
}

func (s *Service) acceptTest(w http.ResponseWriter, r *http.Request, tx *sql.Tx, actor string) error {
	var req channelinput.TestChannelRequest
	if !httpx.Decode(w, r, &req) {
		return nil
	}
	if err := channelinput.ValidateTest(req); err != nil {
		return err
	}
	ctx := r.Context()
	c, err := lockChannel(ctx, tx, r.PathValue("id"))
	if err != nil {
		return err
	}
	if err = channelinput.CheckRevision(req.Revision, c.Revision); err != nil {
		return err
	}
	if a := channelinput.EvaluateTestable(c.state()); !a.Available {
		return invalid("revision", a.Reason)
	}
	id := store.UID()
	requestID := audit.RequestMetaFromContext(ctx).RequestID
	if requestID == "" {
		requestID = store.UID()
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO notification_deliveries(id,purpose,source_id,event,event_version,channel_id,channel_revision,request_id)
 VALUES($1,'test',$2,'test',$1,$2,$3,$4)`, id, c.ID, c.Revision, requestID)
	if err != nil {
		return err
	}
	if err = audit.RecordPlatform(ctx, tx, audit.Event{ActorID: actor, Action: "notification.channel.test", ResourceType: "notification_channel", ResourceID: c.ID, Detail: map[string]any{"revision": c.Revision, "testId": id}}); err != nil {
		return err
	}
	httpx.WriteJSON(w, 202, TestAccepted{TestID: id})
	return nil
}

func (s *Service) testResult(w http.ResponseWriter, r *http.Request) {
	var t TestResult
	err := s.DB.QueryRowContext(r.Context(), `SELECT id,channel_id,channel_revision,status,message,request_id,created_at,finished_at
 FROM notification_deliveries WHERE purpose='test' AND id=$1`, r.PathValue("testId")).Scan(&t.TestID, &t.ChannelID, &t.Revision, &t.Status, &t.Message, &t.RequestID, &t.CreatedAt, &t.FinishedAt)
	if err != nil {
		respondError(w, r, err)
		return
	}
	httpx.WriteJSON(w, 200, t)
}

// IntegrationState reports the worst current test of all enabled channels.
// A pending or uncertain test never inherits a previous green status.
func IntegrationState(ctx context.Context, db *sql.DB) (int, string, string, *time.Time, error) {
	var count int
	var status, message string
	var at *time.Time
	err := db.QueryRowContext(ctx, `SELECT count(*) OVER (),coalesce(t.status,''),coalesce(t.message,''),coalesce(t.finished_at,t.created_at)
 FROM notification_channels c`+currentTest+` WHERE c.enabled
 ORDER BY CASE t.status WHEN 'failed' THEN 0 WHEN 'succeeded' THEN 2 ELSE 1 END,
 t.created_at DESC NULLS LAST,c.id LIMIT 1`).Scan(&count, &status, &message, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "untested", "", nil, nil
	}
	switch status {
	case "succeeded":
		status = "passed"
	case "failed":
	default:
		status = "untested"
	}
	return count, status, message, at, err
}
