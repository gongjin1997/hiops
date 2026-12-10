// Package scriptapproval shows how an approved script stays approved only
// for the content that was reviewed (audit 2026-12-09, problems 7 and 12).
//
//   - The database resets an approved script to draft when its content,
//     type, execution user, parameter rules or digest change, whichever path
//     writes the row (problem 7 c, d).
//   - Approval binds to the digest the approver reviewed; content changed in
//     between is not approved (problem 7 a).
//   - Signing takes only approved scripts whose content still matches the
//     approved digest and reports the others (problem 7 b).
//   - A blank status means "registered before approvals existed": it is
//     never treated as approved, it can be submitted directly, and the
//     pre-run check names the real reason (problem 12).
//
// The column names follow ops_script_t, so the trigger carries over as is.
package scriptapproval

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// Schema creates the example table and its guard trigger.
const Schema = `
CREATE TABLE scripts (
 id bigserial PRIMARY KEY,
 appid text NOT NULL,
 script_name text NOT NULL,
 type text NOT NULL DEFAULT 'shell',
 content text NOT NULL,
 execute_user text NOT NULL DEFAULT '',
 param_rules jsonb NOT NULL DEFAULT '{}',
 script_status text CHECK (script_status IN ('', 'draft', 'pending_approval', 'approved', 'revoked')),
 sha256 text,
 UNIQUE (appid, script_name),
 -- A CHECK whose expression is NULL passes, so a NULL digest must be
 -- turned into a value that fails: sha256 ~ '...' alone lets NULL through.
 CONSTRAINT scripts_approved_digest CHECK (script_status IS DISTINCT FROM 'approved' OR coalesce(sha256, '') ~ '^[0-9a-f]{64}$')
);

-- Any write path that changes what an approved script runs sends it back
-- to draft: the old script interface, imports, environment copies, manual SQL.
CREATE FUNCTION scripts_reset_approval() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF OLD.script_status = 'approved'
    AND (NEW.content, NEW.type, NEW.execute_user, NEW.param_rules, NEW.sha256)
        IS DISTINCT FROM (OLD.content, OLD.type, OLD.execute_user, OLD.param_rules, OLD.sha256) THEN
  NEW.script_status := 'draft';
 END IF;
 RETURN NEW;
END $$;

CREATE TRIGGER scripts_reset_approval BEFORE UPDATE ON scripts
 FOR EACH ROW EXECUTE FUNCTION scripts_reset_approval();
`

// Status is a script's approval state.
type Status string

const (
	// Unconfirmed is a blank or NULL status: the script was registered
	// before approvals existed. It is not approved.
	Unconfirmed Status = "unconfirmed"
	Draft       Status = "draft"
	Pending     Status = "pending_approval"
	Approved    Status = "approved"
	Revoked     Status = "revoked"
)

// ParseStatus is the one place that reads the stored status. Use it in the
// list, the detail page, the pre-checks and signing alike.
func ParseStatus(raw sql.NullString) Status {
	switch s := Status(strings.TrimSpace(raw.String)); s {
	case Draft, Pending, Approved, Revoked:
		return s
	default:
		return Unconfirmed
	}
}

// Label is the text shown in the script list.
func (s Status) Label() string {
	switch s {
	case Draft:
		return "草稿"
	case Pending:
		return "待批准"
	case Approved:
		return "已批准"
	case Revoked:
		return "已撤销"
	default:
		return "待确认（升级前登记）"
	}
}

var (
	// ErrNotApproved and ErrNodeNotSynced keep the two causes of "the node
	// cannot run this script" apart, so the message sends people to the
	// right place.
	ErrNotApproved   = errors.New("脚本尚未批准")
	ErrNodeNotSynced = errors.New("目标节点尚未同步已批准的脚本")
	ErrChanged       = errors.New("脚本内容在审阅后有变化，请重新审阅")
	ErrState         = errors.New("脚本当前状态不能执行这个操作")
)

// Digest is the lowercase hex SHA-256 of a script's content.
func Digest(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// Submit sends a draft, revoked or unconfirmed script for approval.
func Submit(ctx context.Context, db *sql.DB, id int64) error {
	res, err := db.ExecContext(ctx, `UPDATE scripts SET script_status='pending_approval'
 WHERE id=$1 AND coalesce(script_status,'') IN ('', 'draft', 'revoked')`, id)
	return oneRow(res, err)
}

// Approve approves the content the approver reviewed. If the content
// changed after it was shown, the approval is refused.
func Approve(ctx context.Context, db *sql.DB, id int64, reviewed string) error {
	res, err := db.ExecContext(ctx, `UPDATE scripts SET script_status='approved', sha256=$2
 WHERE id=$1 AND script_status='pending_approval'
   AND encode(sha256(convert_to(content, 'UTF8')), 'hex')=$2`, id, reviewed)
	if err := oneRow(res, err); !errors.Is(err, ErrState) {
		return err
	}
	var status sql.NullString
	var content string
	err = db.QueryRowContext(ctx, `SELECT script_status, content FROM scripts WHERE id=$1`, id).Scan(&status, &content)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrState
	}
	if err != nil {
		return err
	}
	if ParseStatus(status) == Pending && Digest(content) != reviewed {
		return ErrChanged
	}
	return ErrState
}

// Entry is one script in a signed bundle.
type Entry struct {
	Name, Digest, Content string
}

// Bundle returns the scripts of an app that may be signed for the nodes,
// and the names of approved scripts whose content no longer matches the
// approved digest; list those as "内容与批准时不一致" and do not sign them.
func Bundle(ctx context.Context, db *sql.DB, app string) (signed []Entry, mismatched []string, err error) {
	rows, err := db.QueryContext(ctx, `SELECT script_name, content, sha256 FROM scripts
 WHERE appid=$1 AND script_status='approved' ORDER BY script_name`, app)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var e Entry
		var approved string
		if err := rows.Scan(&e.Name, &e.Content, &approved); err != nil {
			return nil, nil, err
		}
		if e.Digest = Digest(e.Content); e.Digest != approved {
			mismatched = append(mismatched, e.Name)
			continue
		}
		signed = append(signed, e)
	}
	return signed, mismatched, rows.Err()
}

// CheckRunnable is the check before a job is submitted: nodeDigests holds
// the digest each target node has registered for the script.
func CheckRunnable(ctx context.Context, db *sql.DB, app, name string, nodeDigests map[string]string) error {
	var status sql.NullString
	var content, approved sql.NullString
	err := db.QueryRowContext(ctx, `SELECT script_status, content, sha256 FROM scripts WHERE appid=$1 AND script_name=$2`,
		app, name).Scan(&status, &content, &approved)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w：脚本 %s 不存在", ErrNotApproved, name)
	}
	if err != nil {
		return err
	}
	if s := ParseStatus(status); s != Approved {
		return fmt.Errorf("%w：脚本 %s 的状态是“%s”", ErrNotApproved, name, s.Label())
	}
	digest := Digest(content.String)
	if digest != approved.String {
		return fmt.Errorf("%w：脚本 %s 的内容与批准时不一致", ErrNotApproved, name)
	}
	for node, have := range nodeDigests {
		if have != digest {
			return fmt.Errorf("%w：节点 %s", ErrNodeNotSynced, node)
		}
	}
	return nil
}

func oneRow(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrState
	}
	return nil
}
