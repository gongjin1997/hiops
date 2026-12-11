package engineering

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"

	hiapproval "hiops/internal/approval"
	"hiops/internal/deploy"
	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/keyring"
	"hiops/internal/store"
)

const engineeringFileApprovalField = "sealedModelFileApproval"

var errEngineeringFileGraphBusy = errors.New("工程模板正等待受理")

func stripEngineeringFileApproval(config httpx.PortalInput) {
	delete(config, "modelFileApproval")
	delete(config, engineeringFileApprovalField)
	if params := mapField(config, "params"); params != nil {
		delete(params, "modelFileApproval")
		delete(params, engineeringFileApprovalField)
	}
}

func (s *Service) engineeringModelFileRevision(ctx context.Context, tx *sql.Tx, config httpx.PortalInput) (string, error) {
	if !strings.EqualFold(httpx.PortalText(config, "kind"), "appDeploy") {
		return "", nil
	}
	params := mapField(config, "params")
	if mapField(params, "goRelease") != nil {
		return "", nil
	}
	app := historicalText(params, "appid", "appId")
	if app == "" {
		app = s.LegacyAppID()
	}
	if app != s.LegacyAppID() {
		return "", nil
	}
	model := httpx.PortalText(params, "id")
	if model == "" {
		model = httpx.PortalText(config, "model")
	}
	return deploy.DeliveryModelFileRevision(ctx, tx, app, model,
		strings.EqualFold(httpx.PortalText(params, "templateType"), "groupModel"))
}

func (s *Service) engineeringFileApprovalScope(run, id, actor, revision string, config httpx.PortalInput) string {
	return "engineering-file-risk-v1/" + store.TokenDigest(strings.Join([]string{s.LegacyProject(), s.LegacyAppID(), run, id, actor,
		revision, Marshal(config)}, "\x00"))
}

func (s *Service) sealEngineeringFileApproval(ctx context.Context, tx *sql.Tx, req *http.Request, run, id, actor string, config httpx.PortalInput) (string, error) {
	enabled, err := hiapproval.ReadRiskPolicy(ctx, tx, s.LegacyProject(), hiapproval.RiskSendFile)
	if err != nil || !enabled {
		return "", err
	}
	revision, err := s.engineeringModelFileRevision(ctx, tx, config)
	if err != nil || revision == "" {
		return "", err
	}
	approval, err := s.ApproveModelFile(req, tx, s.LegacyProject(), s.LegacyAppID(), actor)
	if err != nil {
		var denied contract.IACScriptRejection
		if errors.As(err, &denied) {
			return "", iam.PolicyError(denied.Error())
		}
		return "", err
	}
	owner := s.engineeringFileApprovalScope(run, id, actor, revision, config)
	sealed, err := keyring.SealCredential(s.Delivery.CredentialKey, owner, approval)
	if err != nil {
		return "", iam.PolicyError("工程模型文件审批无法绑定到当前任务")
	}
	return base64.RawStdEncoding.EncodeToString(sealed), nil
}

func (s *Service) openEngineeringFileApproval(ctx context.Context, tx *sql.Tx, item engineeringItem) (string, error) {
	sealed := httpx.PortalText(item.config, engineeringFileApprovalField)
	stripEngineeringFileApproval(item.config)
	enabled, err := hiapproval.ReadRiskPolicy(ctx, tx, s.LegacyProject(), hiapproval.RiskSendFile)
	if err != nil || !enabled && sealed == "" {
		return "", err
	}
	locked, err := s.TryStackStatusWriteLock(ctx, tx)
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
		return "", iam.PolicyError("工程模型文件审批缺失或模板已经变更")
	}
	raw, err := base64.RawStdEncoding.DecodeString(sealed)
	if err != nil {
		return "", iam.PolicyError("工程模型文件审批归属无效")
	}
	owner := s.engineeringFileApprovalScope(item.run, item.service, item.actor, revision, item.config)
	approval, err := keyring.OpenCredential(s.Delivery.CredentialKey, owner, raw)
	if err != nil || approval == "" {
		return "", iam.PolicyError("工程模型文件审批归属无效")
	}
	allowed, err := s.ModelFileRiskAllowed(ctx, tx, contract.ModelFileOrder{
		IACFileHandoff: contract.IACFileHandoff{IACAgentBatch: contract.IACAgentBatch{Environment: s.LegacyProject(), App: s.LegacyAppID(), Actor: item.actor}},
		RiskApproval:   approval,
	})
	if err != nil {
		return "", err
	}
	if !allowed {
		return "", iam.PolicyError("工程模型文件审批已失效")
	}
	return approval, nil
}
