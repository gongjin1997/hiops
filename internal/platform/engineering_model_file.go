package platform

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"

	"liveops/internal/legacyappmodel"
	"liveops/internal/legacyobject"
)

const engineeringFileApprovalField = "sealedModelFileApproval"

var errEngineeringFileGraphBusy = errors.New("工程模板正等待受理")

func stripEngineeringFileApproval(config portalInput) {
	delete(config, "modelFileApproval")
	delete(config, engineeringFileApprovalField)
	if params := mapField(config, "params"); params != nil {
		delete(params, "modelFileApproval")
		delete(params, engineeringFileApprovalField)
	}
}

func (s *Server) engineeringModelFileRevision(ctx context.Context, tx *sql.Tx, config portalInput) (string, error) {
	if !strings.EqualFold(portalText(config, "kind"), "appDeploy") {
		return "", nil
	}
	params := mapField(config, "params")
	if mapField(params, "goRelease") != nil {
		return "", nil
	}
	app := historicalText(params, "appid", "appId")
	if app == "" {
		app = s.legacyAppID()
	}
	if app != s.legacyAppID() {
		return "", nil
	}
	model := portalText(params, "id")
	if model == "" {
		model = portalText(config, "model")
	}
	return legacyappmodel.DeliveryModelFileRevision(ctx, tx, app, model,
		strings.EqualFold(portalText(params, "templateType"), "groupModel"))
}

func (s *Server) engineeringFileApprovalScope(run, id, actor, revision string, config portalInput) string {
	return "engineering-file-risk-v1/" + tokenDigest(strings.Join([]string{s.legacyProject(), s.legacyAppID(), run, id, actor,
		revision, marshalEngineering(config)}, "\x00"))
}

func (s *Server) sealEngineeringFileApproval(ctx context.Context, tx *sql.Tx, req *http.Request, run, id, actor string, config portalInput) (string, error) {
	enabled, err := readRiskPolicy(ctx, tx, s.legacyProject(), riskSendFile)
	if err != nil || !enabled {
		return "", err
	}
	revision, err := s.engineeringModelFileRevision(ctx, tx, config)
	if err != nil || revision == "" {
		return "", err
	}
	approval, err := s.approveModelFile(req, tx, s.legacyProject(), s.legacyAppID(), actor)
	if err != nil {
		var denied legacyappmodel.IACScriptRejection
		if errors.As(err, &denied) {
			return "", policyError(denied.Error())
		}
		return "", err
	}
	owner := s.engineeringFileApprovalScope(run, id, actor, revision, config)
	sealed, err := legacyobject.SealCredential(s.options.Delivery.CredentialKey, owner, approval)
	if err != nil {
		return "", policyError("工程模型文件审批无法绑定到当前任务")
	}
	return base64.RawStdEncoding.EncodeToString(sealed), nil
}

func (s *Server) openEngineeringFileApproval(ctx context.Context, tx *sql.Tx, item engineeringItem) (string, error) {
	sealed := portalText(item.config, engineeringFileApprovalField)
	stripEngineeringFileApproval(item.config)
	enabled, err := readRiskPolicy(ctx, tx, s.legacyProject(), riskSendFile)
	if err != nil || !enabled && sealed == "" {
		return "", err
	}
	locked, err := tryStackStatusWriteLock(ctx, tx)
	if err != nil {
		return "", err
	}
	if !locked {
		return "", errEngineeringFileGraphBusy
	}
	revision, err := s.engineeringModelFileRevision(ctx, tx, item.config)
	if err != nil {
		return "", err
	}
	if revision == "" && sealed == "" {
		return "", nil
	}
	if revision == "" || sealed == "" {
		return "", policyError("工程模型文件审批缺失或模板已经变更")
	}
	raw, err := base64.RawStdEncoding.DecodeString(sealed)
	if err != nil {
		return "", policyError("工程模型文件审批归属无效")
	}
	owner := s.engineeringFileApprovalScope(item.run, item.service, item.actor, revision, item.config)
	approval, err := legacyobject.OpenCredential(s.options.Delivery.CredentialKey, owner, raw)
	if err != nil || approval == "" {
		return "", policyError("工程模型文件审批归属无效")
	}
	allowed, err := modelFileRiskAllowed(ctx, tx, legacyappmodel.ModelFileOrder{
		IACFileHandoff: legacyappmodel.IACFileHandoff{IACAgentBatch: legacyappmodel.IACAgentBatch{Environment: s.legacyProject(), App: s.legacyAppID(), Actor: item.actor}},
		RiskApproval:   approval,
	})
	if err != nil {
		return "", err
	}
	if !allowed {
		return "", policyError("工程模型文件审批已失效")
	}
	return approval, nil
}
