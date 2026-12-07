package legacyagent

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type SiteRoleLifecycleStatus struct {
	ID          string          `json:"id"`
	Status      string          `json:"status"`
	Message     string          `json:"message"`
	Role        string          `json:"role"`
	Action      string          `json:"action"`
	Source      string          `json:"source"`
	NeedsReview bool            `json:"needsReview"`
	Review      *SiteRoleReview `json:"review,omitempty"`
}

type SiteRoleReviewInput struct {
	State string `json:"state"`
	Note  string `json:"note"`
}

type SiteRoleReview struct {
	State      string    `json:"state"`
	Note       string    `json:"note"`
	Actor      string    `json:"actor"`
	ObservedAt time.Time `json:"observedAt"`
	Source     string    `json:"source"`
}

type siteRoleReviewRow struct {
	actor, state, note sql.NullString
	time               sql.NullTime
}

func (r siteRoleReviewRow) value() *SiteRoleReview {
	if !r.time.Valid {
		return nil
	}
	return &SiteRoleReview{State: r.state.String, Note: r.note.String, Actor: r.actor.String, ObservedAt: r.time.Time.UTC(), Source: "manual"}
}

var (
	ErrSiteRoleReviewInput    = errors.New("请选择现场角色状态并填写事实依据")
	ErrSiteRoleReviewConflict = errors.New("现场复核与当前角色作业或目录不一致")
	siteRoleIDPattern         = regexp.MustCompile(`^[a-f0-9]{32}$`)
)

func siteRoleStatus(id, role, action, host, outcome string, review *SiteRoleReview) SiteRoleLifecycleStatus {
	item := SiteRoleLifecycleStatus{ID: id, Role: role, Action: action, Source: "site", Review: review,
		Status: "failed", Message: "站点管理服务未完成节点运维"}
	switch outcome {
	case "success":
		item.Status = "succeeded"
		switch action {
		case "start":
			item.Message = "启动成功，主机" + host
		case "stop":
			item.Message = "停止成功，主机" + host
		case "install":
			item.Message = "安装成功，主机" + host
		case "upgrade":
			item.Message = "更新" + role + "软件成功，主机" + host
		case "uninstall":
			item.Message = "卸载成功，主机" + host
		default:
			item.Message = "操作成功，主机" + host
		}
	case "dispatched":
		item.Status, item.Message = "leased", "当前目标已有站点角色维护执行中"
	case "unknown":
		item.Status, item.Message, item.NeedsReview = "unknown", providerUncertain, review == nil
		if review != nil {
			item.Message = "现场已人工复核，原作业结果仍未确认"
		}
	}
	return item
}

type siteRoleRecord struct {
	id, role, action, outcome string
	host, binding, directory  string
	state                     sql.NullInt16
	logID, targetID           int
	expired                   bool
	review                    siteRoleReviewRow
}

func (r siteRoleRecord) result() SiteRoleLifecycleStatus {
	return siteRoleStatus(r.id, r.role, r.action, r.host, r.outcome, r.review.value())
}

func readSiteRoleRecord(ctx context.Context, tx *sql.Tx, environment, app, id string) (siteRoleRecord, error) {
	var r siteRoleRecord
	err := tx.QueryRowContext(ctx, `SELECT w.request_id,w.role,w.action,w.outcome,coalesce(l.host_name,''),
 w.log_id,w.directory_id,w.binding_sha256,w.directory_sha256,w.directory_state,
 w.outcome='dispatched' AND w.due<=clock_timestamp(),w.reviewed_by,w.review_state,w.review_note,w.reviewed_at
 FROM liveops_role_runtime w JOIN ap_operate_log_t l ON l.id=w.log_id AND l.app_id=w.app_id
 WHERE w.environment_id=$1 AND w.app_id=$2 AND w.request_id=$3`, environment, app, id).
		Scan(&r.id, &r.role, &r.action, &r.outcome, &r.host, &r.logID, &r.targetID, &r.binding, &r.directory, &r.state,
			&r.expired, &r.review.actor, &r.review.state, &r.review.note, &r.review.time)
	return r, err
}

func expireSiteRoleOperations(ctx context.Context, tx *sql.Tx, environment, app, id, role string, targetID int) error {
	_, err := tx.ExecContext(ctx, `WITH expired AS (
 UPDATE liveops_role_runtime SET outcome='unknown' WHERE environment_id=$1 AND app_id=$2
 AND outcome='dispatched' AND due<=clock_timestamp()
 AND (request_id=$4 OR (role=$5 AND directory_id=$6)) RETURNING log_id)
 UPDATE ap_operate_log_t SET operate_result='unknown',operate_log=$3,last_updated_date=clock_timestamp()
 FROM expired WHERE id=expired.log_id`, environment, app, providerUncertain, id, role, targetID)
	return err
}

// ReadSiteRoleLifecycle reads a site job in the caller's authorized directory
// transaction. Expired transports remain unknown even when no caller retries.
func ReadSiteRoleLifecycle(ctx context.Context, tx *sql.Tx, environment, app, id string) (SiteRoleLifecycleStatus, error) {
	if !siteRoleIDPattern.MatchString(id) {
		return SiteRoleLifecycleStatus{}, sql.ErrNoRows
	}
	item, err := readSiteRoleRecord(ctx, tx, environment, app, id)
	if err != nil || !item.expired {
		return item.result(), err
	}
	op := siteRoleOperation{environment: environment, app: app}
	if err := lockSiteRole(ctx, tx, &op); err != nil {
		return SiteRoleLifecycleStatus{}, err
	}
	if err := expireSiteRoleOperations(ctx, tx, environment, app, id, "", 0); err != nil {
		return SiteRoleLifecycleStatus{}, err
	}
	item, err = readSiteRoleRecord(ctx, tx, environment, app, id)
	return item.result(), err
}

// ReviewSiteRoleLifecycle records an independent, authenticated observation.
// The caller must hold current administrator authority in this transaction.
func ReviewSiteRoleLifecycle(ctx context.Context, tx *sql.Tx, p *HeartbeatProvider, environment, app, id, actor string, in SiteRoleReviewInput) (SiteRoleLifecycleStatus, error) {
	var out SiteRoleLifecycleStatus
	if !siteRoleIDPattern.MatchString(id) {
		return out, sql.ErrNoRows
	}
	in.Note = strings.TrimSpace(in.Note)
	if (in.State != "active" && in.State != "inactive") || in.Note == "" || len(in.Note) > 4096 ||
		!utf8.ValidString(in.Note) || strings.ContainsFunc(in.Note, func(c rune) bool {
		return unicode.IsControl(c) && c != '\n' && c != '\t'
	}) || !heartbeatHeader(actor) {
		return out, ErrSiteRoleReviewInput
	}
	op := siteRoleOperation{environment: environment, app: app}
	if err := lockSiteRole(ctx, tx, &op); err != nil {
		return out, err
	}
	if err := expireSiteRoleOperations(ctx, tx, environment, app, id, "", 0); err != nil {
		return out, err
	}
	item, err := readSiteRoleRecord(ctx, tx, environment, app, id)
	if err != nil {
		return out, err
	}
	if item.outcome != "unknown" {
		return out, ErrSiteRoleReviewConflict
	}
	if review := item.review.value(); review != nil {
		if review.Actor != actor || review.State != in.State || review.Note != in.Note {
			return out, ErrSiteRoleReviewConflict
		}
		return item.result(), nil
	}
	if !p.Matches(environment, app) {
		return out, ErrSiteRoleReviewConflict
	}
	op.action = item.action
	target, ok := p.siteRoles[siteRoleID{item.role, item.targetID}]
	if !ok || p.siteRoleBinding(op.action, target) != item.binding {
		return out, ErrSiteRoleReviewConflict
	}
	op.target = target
	if err := noNativeSiteRoleTarget(ctx, tx, &op); err != nil {
		return out, siteRoleReviewError(err)
	}
	current, err := readSiteRoleTopology(ctx, tx, &op, false)
	if err != nil {
		return out, siteRoleReviewError(err)
	}
	if current.fingerprintForAction(op.action) != item.directory {
		return out, ErrSiteRoleReviewConflict
	}
	observed := sql.NullInt16{Int16: 1, Valid: true}
	if in.State == "active" {
		observed.Int16 = 0
	}
	var newer bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ap_operate_log_t WHERE app_id=$1
 AND target_type=$2 AND target_id=$3 AND id>$4 AND (
 (operate_type IN ('start','stop','install','upgrade','uninstall') AND operate_result IN ('success','succeeded','completed')) OR
 (operate_type='roleStateReview' AND operate_result='observed')))`, app, item.role, item.targetID, item.logID).Scan(&newer)
	if err != nil {
		return out, err
	}
	if newer || current.target.state != item.state && current.target.state != observed {
		return out, ErrSiteRoleReviewConflict
	}
	if current.target.state != observed {
		res, err := tx.ExecContext(ctx, "UPDATE "+siteRoleTable(item.role)+
			" SET state=$3,last_updated_date=clock_timestamp(),last_updated_by=$4 WHERE app_id=$1 AND id=$2 AND xmin::text=$5",
			app, item.targetID, observed.Int16, actor, current.target.revision)
		if err != nil {
			return out, err
		}
		if err := siteRoleOneRow(res); err != nil {
			return out, err
		}
	}
	var reviewed time.Time
	err = tx.QueryRowContext(ctx, `WITH entry AS (
 INSERT INTO ap_operate_log_t(app_id,target_type,target_id,operate_type,operate_result,operate_log,host_ip,host_name,plugin_name,created_by,created_date)
 VALUES($1,$2,$3,'roleStateReview','observed',$4,$5,$6,'base_'||$2,$7,clock_timestamp()) RETURNING id
 )
 UPDATE liveops_role_runtime SET reviewed_at=clock_timestamp(),reviewed_by=$7,review_state=$8,review_note=$9,review_log_id=entry.id
 FROM entry WHERE log_id=$10 AND environment_id=$11 AND outcome='unknown' AND reviewed_at IS NULL RETURNING reviewed_at`,
		app, item.role, item.targetID, "现场人工观察（"+id+"，"+in.State+"） "+in.Note, target.HostIP, target.HostName, actor,
		in.State, in.Note, item.logID, environment).Scan(&reviewed)
	if err != nil {
		return out, err
	}
	out = item.result()
	out.Review = &SiteRoleReview{State: in.State, Note: in.Note, Actor: actor, ObservedAt: reviewed.UTC(), Source: "manual"}
	return siteRoleStatus(out.ID, out.Role, out.Action, item.host, item.outcome, out.Review), nil
}

func siteRoleReviewError(err error) error {
	var rejected siteRoleRejection
	if errors.As(err, &rejected) || errors.Is(err, sql.ErrNoRows) {
		return ErrSiteRoleReviewConflict
	}
	return err
}
