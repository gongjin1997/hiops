package enroll

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"hiops/internal/agentproto"
	auditpkg "hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/release"
	"hiops/internal/store"
)

const enrollmentRecordColumns = `id,node_id,node_name,node_address,node_environment,
 CASE WHEN status IN ('issued','claimed') AND expires_at<=clock_timestamp() THEN 'expired' ELSE status END,expires_at`

type storedNodeEnrollment struct {
	agentproto.EnrollRecord
	binding     enrollmentBinding
	tokenHash   string
	agentSHA256 string
	credential  string
	expired     bool
}

func scanEnrollmentRecord(row release.CatalogScanner) (agentproto.EnrollRecord, error) {
	var r agentproto.EnrollRecord
	err := row.Scan(&r.ID, &r.NodeID, &r.Name, &r.Address, &r.Environment, &r.Status, &r.ExpiresAt)
	return r, err
}

func (s *Service) listNodeEnrollments(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.IAM.Project(w, r, "viewer"); !ok {
		return
	}
	rows, err := s.DB.QueryContext(r.Context(), `SELECT `+enrollmentRecordColumns+` FROM node_enrollments
 WHERE project_id=$1 ORDER BY created_at DESC,id LIMIT 200`, r.PathValue("project"))
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer rows.Close()
	records := make([]agentproto.EnrollRecord, 0)
	for rows.Next() {
		record, err := scanEnrollmentRecord(rows)
		if err != nil {
			httpx.RespondReleaseError(w, err)
			return
		}
		records = append(records, record)
	}
	if err = rows.Err(); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, release.CatalogItems[agentproto.EnrollRecord]{Items: records})
}

func (s *Service) getNodeEnrollment(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.IAM.Project(w, r, "viewer"); !ok {
		return
	}
	record, err := scanEnrollmentRecord(s.DB.QueryRowContext(r.Context(), `SELECT `+enrollmentRecordColumns+`
 FROM node_enrollments WHERE project_id=$1 AND id=$2`, r.PathValue("project"), r.PathValue("id")))
	if errors.Is(err, sql.ErrNoRows) {
		err = &httpx.ReleaseError{Status: 404, Message: "当前环境不存在该首次接入票据"}
	}
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, record)
}

func (s *Service) revokeNodeEnrollment(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.IAM.Project(w, r, "admin")
	if !ok {
		return
	}
	record, err := s.revokeEnrollment(r, actor.ID)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, record)
}

func (s *Service) revokeEnrollment(r *http.Request, actor string) (agentproto.EnrollRecord, error) {
	ctx, project, id := r.Context(), r.PathValue("project"), r.PathValue("id")
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return agentproto.EnrollRecord{}, err
	}
	defer tx.Rollback()
	if _, _, err = iam.LockLocalSession(r, tx, actor, false); err != nil {
		return agentproto.EnrollRecord{}, err
	}
	if err = release.AuthorizeChange(ctx, tx, project, actor, "admin"); err != nil {
		return agentproto.EnrollRecord{}, err
	}
	record, err := scanEnrollmentRecord(tx.QueryRowContext(ctx, `SELECT `+enrollmentRecordColumns+`
 FROM node_enrollments WHERE project_id=$1 AND id=$2 FOR UPDATE`, project, id))
	if errors.Is(err, sql.ErrNoRows) {
		return record, &httpx.ReleaseError{Status: 404, Message: "当前环境不存在该首次接入票据"}
	}
	if err != nil {
		return record, err
	}
	switch record.Status {
	case "online":
		return record, &httpx.ReleaseError{Status: 409, Message: "节点已接入，请在节点管理中停用或轮换其节点凭据"}
	case "revoked", "expired":
		return record, nil
	}
	_, err = tx.ExecContext(ctx, `UPDATE node_enrollments
 SET status='revoked',credential_hash=NULL,revoked_at=clock_timestamp() WHERE id=$1`, id)
	if err == nil {
		err = auditpkg.Record(ctx, tx, project, actor, "node.enrollment.revoke", id)
	}
	if err == nil {
		err = tx.Commit()
	}
	record.Status = "revoked"
	return record, err
}

func (s *Service) claimNodeEnrollment(w http.ResponseWriter, r *http.Request) {
	var in agentproto.EnrollClaim
	if !httpx.DecodeLimit(w, r, &in, 4<<10) {
		return
	}
	if !agentproto.ValidProvisionDigest(in.CredentialHash) || in.CredentialHash == store.TokenDigest("") {
		httpx.Fail(w, 422, "节点凭据摘要无效")
		return
	}
	s.processNodeEnrollment(w, r, in.ID, in.Name, in.Address, in.AgentSHA256, in.CredentialHash, false)
}

func (s *Service) observeNodeEnrollment(w http.ResponseWriter, r *http.Request) {
	var in agentproto.EnrollObserve
	if !httpx.DecodeLimit(w, r, &in, 4<<10) {
		return
	}
	s.processNodeEnrollment(w, r, in.ID, in.Name, in.Address, in.AgentSHA256, "", true)
}

func (s *Service) processNodeEnrollment(w http.ResponseWriter, r *http.Request, id, name, address, agentSHA, credential string, observe bool) {
	if !release.ValidReleaseText(id, 128) || !enrollmentHostName.MatchString(name) || !agentproto.ValidProvisionDigest(agentSHA) {
		httpx.Fail(w, 422, "首次接入的编号、主机名或发行摘要无效")
		return
	}
	if _, ok := enrollmentIP(address); !ok {
		httpx.Fail(w, 422, "本机 IP 地址无效")
		return
	}
	record, err := s.completeEnrollment(r, id, name, address, agentSHA, credential, observe)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, record)
}

func (s *Service) completeEnrollment(r *http.Request, id, name, address, agentSHA, credential string, observe bool) (agentproto.EnrollRecord, error) {
	token, presentedNode := "", ""
	if observe {
		presentedNode, token = release.AgentHeader(r)
	} else {
		token = enrollmentBearer(r)
	}
	denied := &httpx.ReleaseError{Status: 401, Message: "首次接入凭据无效"}
	if token == "" {
		return agentproto.EnrollRecord{}, denied
	}
	ctx := r.Context()
	var project, actor, nodeID, expected string
	err := s.DB.QueryRowContext(ctx, `SELECT project_id,actor,node_id,
 CASE WHEN $2 THEN coalesce(credential_hash,'') ELSE token_hash END
 FROM node_enrollments WHERE id=$1`, id, observe).Scan(&project, &actor, &nodeID, &expected)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (!enrollmentHashEqual(expected, token) || observe && presentedNode != nodeID) {
		return agentproto.EnrollRecord{}, denied
	}
	if err != nil {
		return agentproto.EnrollRecord{}, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return agentproto.EnrollRecord{}, err
	}
	defer tx.Rollback()
	// User first, then environment, as with local administrative writes.
	var accountVersion string
	err = tx.QueryRowContext(ctx, `SELECT u.xmin::text FROM iam_users u WHERE u.id=$1 AND `+iam.ActiveLocalAccount+` FOR SHARE`, actor).Scan(&accountVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return agentproto.EnrollRecord{}, &httpx.ReleaseError{Status: 403, Message: "签发账号已停用"}
	}
	if err != nil {
		return agentproto.EnrollRecord{}, err
	}
	if err = store.LockReleaseProject(ctx, tx, project); err != nil {
		return agentproto.EnrollRecord{}, err
	}
	record, err := loadLockedEnrollment(ctx, tx, project, id)
	if err != nil {
		return agentproto.EnrollRecord{}, err
	}
	if observe {
		expected = record.credential
	} else {
		expected = record.tokenHash
	}
	if record.Status == "revoked" || record.Status == "expired" || record.expired && !(observe && record.Status == "online") {
		return agentproto.EnrollRecord{}, &httpx.ReleaseError{Status: 410, Message: "首次接入票据已撤销或到期"}
	}
	if !enrollmentHashEqual(expected, token) || observe && presentedNode != record.NodeID {
		return agentproto.EnrollRecord{}, denied
	}
	if !enrollmentHashEqual(record.agentSHA256, agentSHA) || (!observe && credential == record.tokenHash) ||
		record.Name != name || !sameEnrollmentIP(record.Address, address) {
		return agentproto.EnrollRecord{}, &httpx.ReleaseError{Status: 409, Message: "首次接入的主机身份或发行摘要与批准内容不符"}
	}
	if !observe && record.credential != "" && !enrollmentHashEqual(record.credential, credential) {
		return agentproto.EnrollRecord{}, &httpx.ReleaseError{Status: 409, Message: "此票据已由另一节点凭据认领"}
	}
	node, err := s.revalidateEnrollment(ctx, tx, record)
	if err != nil {
		return agentproto.EnrollRecord{}, err
	}
	if !observe || record.Status != "online" {
		var expired bool
		err = tx.QueryRowContext(ctx, "SELECT expires_at<=clock_timestamp() FROM node_enrollments WHERE id=$1", id).Scan(&expired)
		if err != nil {
			return agentproto.EnrollRecord{}, err
		}
		if expired {
			return agentproto.EnrollRecord{}, &httpx.ReleaseError{Status: 410, Message: "首次接入票据已到期"}
		}
	}
	switch {
	case record.Status == "online", !observe && record.Status == "claimed":
		return record.EnrollRecord, nil
	case observe:
		err = s.activateEnrollment(ctx, tx, record, node)
		record.Status = "online"
	default:
		err = advanceEnrollment(ctx, tx, `UPDATE node_enrollments SET status='claimed',credential_hash=$2,claimed_at=clock_timestamp()
 WHERE id=$1 AND status='issued' AND expires_at>clock_timestamp()`, id, credential)
		record.Status = "claimed"
	}
	if err == nil {
		err = auditpkg.Record(ctx, tx, project, actor, "node.enrollment."+record.Status, id)
	}
	if err == nil {
		err = tx.Commit()
	}
	return record.EnrollRecord, err
}

func loadLockedEnrollment(ctx context.Context, tx *sql.Tx, project, id string) (storedNodeEnrollment, error) {
	var record storedNodeEnrollment
	record.binding.project = project
	err := tx.QueryRowContext(ctx, `SELECT id,node_id,node_name,node_address,node_environment,status,expires_at,
 actor,actor_version,membership_version,project_revision,target_revision,node_version,cmdb_app,cmdb_asset,
 token_hash,agent_sha256,coalesce(credential_hash,''),expires_at<=clock_timestamp()
 FROM node_enrollments WHERE project_id=$1 AND id=$2 FOR UPDATE`, project, id).
		Scan(&record.ID, &record.NodeID, &record.Name, &record.Address, &record.Environment, &record.Status, &record.ExpiresAt,
			&record.binding.actor, &record.binding.actorVersion, &record.binding.membershipVersion, &record.binding.projectRevision,
			&record.binding.targetRevision, &record.binding.nodeVersion, &record.binding.app, &record.binding.asset, &record.tokenHash,
			&record.agentSHA256, &record.credential, &record.expired)
	return record, err
}

func (s *Service) revalidateEnrollment(ctx context.Context, tx *sql.Tx, record storedNodeEnrollment) (enrollmentNode, error) {
	binding, current := record.binding, record.binding
	if err := readEnrollmentAuthority(ctx, tx, &current); err != nil {
		return enrollmentNode{}, err
	}
	// A completed boot may be read back after backup restoration. Identity and
	// current authority still have to match; PostgreSQL xmin is not durable
	// across pg_restore and cannot authenticate a new transition.
	if record.Status != "online" && (current.actorVersion != binding.actorVersion || current.membershipVersion != binding.membershipVersion) {
		return enrollmentNode{}, &httpx.ReleaseError{Status: 403, Message: "签发账号或环境授权已经变更"}
	}
	_, projectRevision, targetRevision, err := resolveEnrollmentEnvironment(ctx, tx, binding.project, record.Environment)
	if err != nil {
		return enrollmentNode{}, err
	}
	if record.Status != "online" && (projectRevision != binding.projectRevision || targetRevision != binding.targetRevision) {
		return enrollmentNode{}, &httpx.ReleaseError{Status: 409, Message: "签发绑定的环境或部署目标已经变更"}
	}
	if binding.app != "" {
		if err = s.withEnrollmentAsset(ctx, tx, &binding, record.Name, record.Address, false); err != nil {
			return enrollmentNode{}, err
		}
	}
	nodes, err := matchingEnrollmentNodes(ctx, tx, binding.project, record.Name, record.Address)
	if err != nil {
		return enrollmentNode{}, err
	}
	if len(nodes) != 1 {
		return enrollmentNode{}, &httpx.ReleaseError{Status: 409, Message: "签发绑定的节点身份不再唯一"}
	}
	node := nodes[0]
	if node.id != record.NodeID || node.name != record.Name || node.address != record.Address ||
		node.environment != record.Environment || node.disabled {
		return enrollmentNode{}, &httpx.ReleaseError{Status: 409, Message: "签发绑定的节点属性或状态已经变更"}
	}
	if record.Status == "online" {
		if !enrollmentHashEqual(node.credential, record.credential) {
			return enrollmentNode{}, &httpx.ReleaseError{Status: 409, Message: "节点凭据已经轮换"}
		}
		return node, nil
	}
	if node.version != binding.nodeVersion || node.seen {
		return enrollmentNode{}, &httpx.ReleaseError{Status: 409, Message: "节点已经变更或建立其他有效连接"}
	}
	if node.credential != "" {
		if err = ensureEnrollmentNodeIdle(ctx, tx, binding.project, node); err != nil {
			return enrollmentNode{}, err
		}
	}
	return node, nil
}

func (s *Service) activateEnrollment(ctx context.Context, tx *sql.Tx, record storedNodeEnrollment, node enrollmentNode) error {
	record.binding.nodeID = node.id
	record.binding.nodeEnv = node.environment
	var err error
	if record.binding.app != "" {
		err = s.withEnrollmentAsset(ctx, tx, &record.binding, node.name, node.address, true)
	} else {
		err = s.registerEnrolledHost(ctx, tx, &record.binding, node.name, node.address)
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE node_agents SET token_hash=$2,last_seen=clock_timestamp(),
 reported_version=NULL,reported_revision=NULL,poll_protocol=NULL,poll_observed_at=NULL,
 host_asset_id=CASE WHEN $3<>'' THEN $3 ELSE host_asset_id END WHERE id=$1`, node.id, record.credential, record.binding.asset); err != nil {
		return err
	}
	return advanceEnrollment(ctx, tx, `UPDATE node_enrollments SET status='online',observed_at=clock_timestamp()
 WHERE id=$1 AND status='claimed' AND expires_at>clock_timestamp()`, record.ID)
}

func advanceEnrollment(ctx context.Context, tx *sql.Tx, update string, args ...any) error {
	result, err := tx.ExecContext(ctx, update, args...)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return &httpx.ReleaseError{Status: 410, Message: "首次接入票据已到期或状态已变化"}
	}
	return err
}
