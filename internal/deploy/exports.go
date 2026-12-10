package deploy

import (
	"context"
	"database/sql"
	"io"
	"net/http"

	"hiops/internal/agentproto"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/group"
	"hiops/internal/deploy/install"
	"hiops/internal/deploy/kitting"
	"hiops/internal/deploy/model"
	"hiops/internal/deploy/modelfile"
	"hiops/internal/deploy/runconfig"
	"hiops/internal/deploy/stack"
	"hiops/internal/observe"
)

const (
	ServicePrefix              = contract.ServicePrefix
	Prefix                     = contract.Prefix
	DeployPrefix               = contract.DeployPrefix
	FilePrefix                 = contract.FilePrefix
	GroupPrefix                = contract.GroupPrefix
	MetaSourcePrefix           = contract.MetaSourcePrefix
	StackPrefix                = contract.StackPrefix
	StackStatusDeployPath      = contract.StackStatusDeployPath
	SyncPrefix                 = contract.SyncPrefix
	ComponentTemplatePrefix    = contract.ComponentTemplatePrefix
	ComponentTypeGeneral       = contract.ComponentTypeGeneral
	ComponentStatusActive      = contract.ComponentStatusActive
	ComponentStatusDisabled    = contract.ComponentStatusDisabled
	VersionedModelPrefix       = contract.VersionedModelPrefix
	AppModelVersionPrefix      = contract.AppModelVersionPrefix
	VersionedGroupPrefix       = contract.VersionedGroupPrefix
	AppModelGroupVersionPref   = contract.AppModelGroupVersionPref
	ModelFileTransportPrefix   = contract.ModelFileTransportPrefix
	ModelScriptTransportPrefix = contract.ModelScriptTransportPrefix
	IACInstallMinionExecutor   = contract.IACInstallMinionExecutor
	IACInstallMinionIDPrefix   = contract.IACInstallMinionIDPrefix
	ModelInstallIDPrefix       = contract.ModelInstallIDPrefix
	Schema                     = contract.Schema
	SplitSchema                = contract.SplitSchema
	RuntimeWorkSchema          = runconfig.RuntimeWorkSchema
	StackOpsSchema             = stack.StackOpsSchema
)

type (
	document                   = contract.Document
	Provider                   = contract.Provider
	ProtectedTargetAuthorizer  = contract.ProtectedTargetAuthorizer
	StorageSources             = contract.StorageSources
	IACNode                    = contract.IACNode
	IACAgentBatch              = contract.IACAgentBatch
	IACAgentOperations         = contract.IACAgentOperations
	IACFileHandoff             = contract.IACFileHandoff
	IACFileRule                = contract.IACFileRule
	IACFileRegistry            = contract.IACFileRegistry
	IACScriptRule              = contract.IACScriptRule
	IACScriptRegistry          = contract.IACScriptRegistry
	IACScriptRejection         = contract.IACScriptRejection
	IACInstallTarget           = contract.IACInstallTarget
	IACInstallOrder            = contract.IACInstallOrder
	IACInstallBinding          = contract.IACInstallBinding
	IACInstallMinionBackend    = contract.IACInstallMinionBackend
	IACInstallRejection        = contract.IACInstallRejection
	ModelFileOrder             = contract.ModelFileOrder
	ModelFileReceipt           = contract.ModelFileReceipt
	ModelFileObservation       = contract.ModelFileObservation
	ModelFileTransport         = contract.ModelFileTransport
	ModelFileSignaturePolicy   = contract.ModelFileSignaturePolicy
	ModelScriptOrder           = contract.ModelScriptOrder
	ModelScriptObservation     = contract.ModelScriptObservation
	ModelScriptTransport       = contract.ModelScriptTransport
	StackConfigOrigin          = contract.StackConfigOrigin
	StackStatusRequest         = contract.StackStatusRequest
	StackStatusBackend         = contract.StackStatusBackend
	StackOpsCommand            = contract.StackOpsCommand
	StackOpsCheck              = contract.StackOpsCheck
	StackOpsConfig             = contract.StackOpsConfig
	StackCommandRequest        = contract.StackCommandRequest
	StackCommandStatus         = contract.StackCommandStatus
	StackCommandBackend        = contract.StackCommandBackend
	StackCheckRunner           = contract.StackCheckRunner
	DeploymentFunctionScope    = runconfig.DeploymentFunctionScope
	DeploymentFunctionResolver = runconfig.DeploymentFunctionResolver
	DeliveryKitting            = kitting.DeliveryKitting
	DeliveryKitItem            = kitting.DeliveryKitItem
)

func ParseIACFileRegistry(raw string) (IACFileRegistry, error) {
	return contract.ParseIACFileRegistry(raw)
}

func ParseIACScriptRegistry(raw string) (IACScriptRegistry, error) {
	return contract.ParseIACScriptRegistry(raw)
}

func CompileIACScriptOutputs(approved, subID string, names []string) string {
	return contract.CompileIACScriptOutputs(approved, subID, names)
}

func ParseIACScriptOutputs(stdout, subID string, names []string) (string, map[string]string) {
	return contract.ParseIACScriptOutputs(stdout, subID, names)
}

func MatchIACFileReceipt(out agentproto.OperationResult, target, user, digest, mode string) *ModelFileReceipt {
	return contract.MatchIACFileReceipt(out, target, user, digest, mode)
}

func StageVerifiedIACFile(ctx context.Context, tx *sql.Tx, source io.Reader, length int64, digest string) error {
	return modelfile.StageVerifiedIACFile(ctx, tx, source, length, digest)
}

func ModelFileClaimAllowed(ctx context.Context, tx *sql.Tx, order ModelFileOrder, host, target string, provider *Provider, credentialKey string, observation bool) (bool, bool, error) {
	return modelfile.ModelFileClaimAllowed(ctx, tx, order, host, target, provider, credentialKey, observation)
}

func ModelInstallClaimAllowed(ctx context.Context, tx *sql.Tx, app, actor, action, modelJob, modelTask, targetID string, providers ...*Provider) (bool, bool, error) {
	return install.ModelInstallClaimAllowed(ctx, tx, app, actor, action, modelJob, modelTask, targetID, providers...)
}

func StackConfigClaimAllowed(ctx context.Context, tx *sql.Tx, order ModelFileOrder, host, target, credentialKey string) (bool, bool, error) {
	return stack.StackConfigClaimAllowed(ctx, tx, order, host, target, credentialKey)
}

func PublishStackConfigReceipt(ctx context.Context, tx *sql.Tx, order ModelFileOrder, host, target string, out agentproto.OperationResult, credentialKey string) error {
	return stack.PublishStackConfigReceipt(ctx, tx, order, host, target, out, credentialKey)
}

func ReadStackStatusTarget(ctx context.Context, tx *sql.Tx, app, id string) (StackStatusRequest, error) {
	return stack.ReadStackStatusTarget(ctx, tx, app, id)
}

func PublishStackStatus(ctx context.Context, tx *sql.Tx, app, id, state string, timedOut, observed bool) error {
	return stack.PublishStackStatus(ctx, tx, app, id, state, timedOut, observed)
}

func IsStackStatusRejection(err error) bool {
	return stack.IsStackStatusRejection(err)
}

func GetTemplateStackOpsTx(ctx context.Context, tx *sql.Tx, app, templateID, templateVersion string) (StackOpsConfig, error) {
	return stack.GetTemplateStackOpsTx(ctx, tx, app, templateID, templateVersion)
}

func SaveTemplateStackOpsTx(ctx context.Context, tx *sql.Tx, app, templateID, templateVersion, actor string, commands []StackOpsCommand, checks []StackOpsCheck) (StackOpsConfig, error) {
	return stack.SaveTemplateStackOpsTx(ctx, tx, app, templateID, templateVersion, actor, commands, checks)
}

func ResolveStackTemplateIdentityTx(ctx context.Context, tx *sql.Tx, app string, stackDoc document) (templateID, templateVersion string, err error) {
	return stack.ResolveStackTemplateIdentityTx(ctx, tx, app, stackDoc)
}

func ResolveStackOpsForStackTx(ctx context.Context, tx *sql.Tx, app, stackID string) (document, StackOpsConfig, error) {
	return stack.ResolveStackOpsForStackTx(ctx, tx, app, stackID)
}

func ResolveStackParamMappings(stackDoc document, mappings map[string]string) map[string]string {
	return stack.ResolveStackParamMappings(stackDoc, mappings)
}

func UpdateStackCheckResultTx(ctx context.Context, tx *sql.Tx, app, stackID, verdict string, results []observe.CheckResult) error {
	return stack.UpdateStackCheckResultTx(ctx, tx, app, stackID, verdict, results)
}

func MigrateComponentTemplatesTx(ctx context.Context, tx *sql.Tx) (int, error) {
	return model.MigrateComponentTemplatesTx(ctx, tx)
}

func StopLocalDeployment(ctx context.Context, tx *sql.Tx, app, family, id string) (bool, error) {
	return group.StopLocalDeployment(ctx, tx, app, family, id)
}

func ReconcileEnvironment(ctx context.Context, db *sql.DB, project, app string, provider *Provider, sources StorageSources,
	authorized func(context.Context, string) (bool, error), audit func(*http.Request, string, string)) error {
	return group.ReconcileEnvironment(ctx, db, project, app, provider, sources, authorized, audit)
}
