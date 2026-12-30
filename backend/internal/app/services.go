package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"hiops/internal/cmdb/definition"
	"hiops/internal/delivery/engineering"
	"hiops/internal/delivery/k8s"
	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	deployapi "hiops/internal/deploy/api"
	"hiops/internal/deploy/apicall"
	"hiops/internal/deploy/flow"
	"hiops/internal/deploy/release"
	depstack "hiops/internal/deploy/stack"
	"hiops/internal/deploy/stackops"
	"hiops/internal/environment"
	"hiops/internal/execution"
	"hiops/internal/gateway"
	"hiops/internal/iam"
	"hiops/internal/node"
	"hiops/internal/node/enroll"
	"hiops/internal/notification"
	"hiops/internal/observe"
	"hiops/internal/ops"
	"hiops/internal/ops/executions"
	"hiops/internal/outbound"
	"hiops/internal/store"
	"hiops/internal/upgrade"
	"log/slog"
	"strings"
)

func (s *Server) NodeService() *node.Service {
	return &node.Service{
		DB:                    s.DB,
		IAM:                   s.IAM,
		Routes:                s.Routes,
		Release:               s.ReleaseService(),
		EnrollmentAgentBinary: s.options.EnrollmentAgentBinary,
	}
}

func (s *Server) OpsService() *ops.Service {
	return &ops.Service{
		DB:                s.DB,
		CredentialKey:     s.options.Delivery.CredentialKey,
		OpenEnvDB:         s.Envs.Open,
		SendStageArtifact: s.sendKernelStageArtifact,
	}
}

func (s *Server) EnvironmentService() *environment.Service {
	return &environment.Service{
		DB:            s.DB,
		IAM:           s.IAM,
		Routes:        s.Routes,
		CredentialKey: s.options.Delivery.CredentialKey,
		OpenEnvDB:     s.Envs.Open,
		OnCreated:     syncReadyVersionTemplatesTx,
	}
}

func (s *Server) EngineeringService() *engineering.Service {
	return &engineering.Service{OpenEnvDB: s.Envs.Open, ObserveService: s.ObserveService}
}

func (s *Server) StackOpsService() *stackops.Service {
	return &stackops.Service{
		DB:                     s.DB,
		OpenEnvDB:              s.Envs.Open,
		Routes:                 s.Routes,
		ProjectAuth:            s.IAM.Project,
		RunNodeServiceCheck:    s.EngineeringService().RunNodeServiceCheck,
		SelectMemberSteps:      deployapi.StackOpsMemberSteps,
		ReadStackSharedParams:  deployapi.StackOpsSharedParams,
		GetTemplateStackOpsTx:  depstack.GetTemplateStackOpsTx,
		SaveTemplateStackOpsTx: depstack.SaveTemplateStackOpsTx,
		RecordCommandTx: func(ctx context.Context, tx *sql.Tx, b *depstack.OpsBinding, jobID, cmd, actor string) error {
			changes := make([]site.ExternalChange, 0, len(b.Members))
			for _, m := range b.Members {
				changes = append(changes, site.ExternalChange{TargetKey: m.HostName, Summary: "堆栈命令 " + cmd})
			}
			return s.Sites.RecordExternalChangesIfTrackedTx(ctx, tx, b.Env, site.ExternalSource{Kind: "stack_ops", RunID: jobID, Actor: actor, StackID: b.ID, ServiceName: b.ServiceName}, changes)
		},
	}
}

func (s *Server) ReleaseService() *release.Service {
	return &release.Service{
		DB: s.DB,

		Routes:              s.Routes,
		SoftwarePackageRoot: s.options.SoftwarePackageRoot,
		OpenEnvDB:           s.Envs.Open,
		CredentialKey:       s.options.Delivery.CredentialKey,
		ProjectAuth:         s.IAM.Project,
		NodeBusyCheck: func(ctx context.Context, tx *sql.Tx, nodeID string) (bool, error) {
			inFlight, err := node.NodeLifecycleInFlight(ctx, tx, nodeID)
			if err != nil || inFlight {
				return inFlight, err
			}
			return enroll.ProvisionInFlight(ctx, tx, nodeID)
		},
		RecordInventoryChangeTx: func(ctx context.Context, tx *sql.Tx, env, target, app, id, summary, actor string) error {
			return s.Sites.RecordExternalChangesIfTrackedTx(ctx, tx, env, site.ExternalSource{Kind: "release", RunID: id, Actor: actor, Application: app}, []site.ExternalChange{{TargetKey: target, Summary: summary}})
		},
	}
}

func (s *Server) FlowService() *flow.Service {
	return &flow.Service{DB: s.DB, Routes: s.Routes, ProjectAuth: s.IAM.Project, Releases: s.ReleaseService()}
}

func (s *Server) GatewayService() *gateway.NativeService {
	return &gateway.NativeService{
		DB:          s.DB,
		Routes:      s.Routes,
		TLSConfig:   s.options.GatewayUpstreamTLS,
		ProjectAuth: s.IAM.Project,
	}
}

func (s *Server) newExecutionService() *execution.Service {
	reg := execution.NewRegistry()
	execution.RegisterBuiltins(reg, s.buildExecutionAdapter())
	reg.MustRegister(&apicall.Platform{DB: s.DB, Key: s.options.Delivery.CredentialKey, Send: apicall.SendHTTPS})
	reg.MustRegister(&k8s.ContainerDeployExecutor{
		DB:            s.DB,
		CredentialKey: s.options.Delivery.CredentialKey,
		SiteService:   s.Sites,
		LoadParamSnapshot: func(ctx context.Context, snapshot, version, service string) (map[string]string, error) {
			return s.snapshotParams(ctx, snapshot, version, service, "container")
		},
	})
	return execution.NewService(execution.Options{
		DB:                s.DB,
		Registry:          reg,
		Routes:            s.Routes,
		ProjectAuth:       s.IAM.Project,
		OnTargetsTerminal: s.targetsFinishedTx,
		OnRunTerminal: func(ctx context.Context, tx *sql.Tx, run execution.Run) error {
			if !deliveryRun(run) {
				return nil
			}
			return s.Workflows.ApplyRunTerminalTx(ctx, tx, run)
		},
	})
}

func deliveryRun(run execution.Run) bool {
	return run.Kind == execution.KindDeliveryPlan || run.Kind == execution.KindDeliveryVerify
}

// targetFinishedTx passes the result of a target on. A host that a deployment
// or a job changed outside of a delivery is noted in the delivery ledger (B09).
// Releases note theirs when the node reports, through the same entry point.
func (s *Server) targetsFinishedTx(ctx context.Context, tx *sql.Tx, run execution.Run, items []execution.TerminalTarget) error {
	if deliveryRun(run) {
		return s.Workflows.ApplyTargetResultsTx(ctx, tx, run, items)
	}
	// B09: one external event per changed, tracked host target.
	// Releases record theirs when the node reports.
	source := site.ExternalSource{Kind: "ops_job", RunID: run.ID, Actor: run.Actor}
	if run.Kind == execution.KindTemplate {
		source.Kind, source.ServiceName = "deploy_stack", run.ServiceName
	}
	name := strings.TrimSpace(run.Name)
	changes := make([]site.ExternalChange, 0, len(items))
	for _, it := range items {
		target := it.Target
		if target.TargetKind != execution.TargetHost || target.Status == execution.StatusSkipped || target.Status == execution.StatusCancelled {
			continue
		}
		summary := name
		if summary == "" {
			summary = it.Step.Name
		}
		changes = append(changes, site.ExternalChange{TargetKey: target.TargetKey, Summary: summary})
	}
	return s.Sites.RecordExternalChangesIfTrackedTx(ctx, tx, run.EnvID, source, changes)
}

func (s *Server) newVersionService() *version.Service {
	return version.NewService(version.Options{
		DB:                s.DB,
		KitRoot:           s.options.Delivery.VersionSourceDir,
		ArtifactStoreRoot: s.options.SoftwarePackageRoot,

		Routes:       s.Routes,
		AccountAdmin: s.IAM.AccountAdmin,
		ActorAuth:    s.IAM.Actor,
		ProjectAuth:  s.IAM.Project,
		OnVersionImported: func(ctx context.Context, pv version.ProductVersion, actorID string) error {
			return errors.Join(k8s.ProposeManifestsOnVersionImport(ctx, s.DB, pv, actorID), s.syncVersionTemplatesOnImport(ctx, pv, actorID))
		},
		OnVersionEnvSync: func(ctx context.Context, envID string, pv version.ProductVersion, actorID string) error {
			return errors.Join(k8s.ProposeManifestsForEnv(ctx, s.DB, envID, pv, actorID), s.SyncVersionTemplatesForEnv(ctx, envID, pv, actorID))
		},
	})
}

func (s *Server) newSiteService() *site.Service {
	sites := site.NewService(site.Options{
		ProjectServices: workflow.PlanningServicesTx,
		DB:              s.DB,
		CredentialKey:   s.options.Delivery.CredentialKey,
		VersionService:  s.Versions,
		PrecheckMaxAge:  s.options.Delivery.PrecheckMaxAge,
		Routes:          s.Routes,
		ProjectAuth:     s.IAM.Project,
		OpenEnvDB:       s.Envs.Open,
		GroupHosts: func(ctx context.Context, tx *sql.Tx, envID string, ids []string, protect bool) (map[string][]string, error) {
			var hosts map[string][]string
			err := store.InEnvironment(ctx, tx, envID, func() error {
				var err error
				hosts, err = definition.GroupHosts(ctx, tx, envID, ids, protect)
				return err
			})
			return hosts, err
		},
	})
	sites.OnSitePlanSaved = s.proposeBoundManifests
	return sites
}

// proposeBoundManifests proposes the container manifests that come with a
// product version for the services that a saved site plan binds.
func (s *Server) proposeBoundManifests(ctx context.Context, envID, product, versionID string, bindings []site.ServiceBinding, actorID string) {
	if len(bindings) == 0 {
		return
	}
	services := make([]string, 0, len(bindings))
	for _, b := range bindings {
		if b.TargetKind != "host" {
			services = append(services, strings.TrimSpace(b.ServiceName))
		}
	}
	if err := k8s.ProposeInitialManifests(ctx, s.DB, envID, product, versionID, services, actorID); err != nil {
		slog.WarnContext(ctx, "could not propose initial container manifests", "environment", envID, "product", product, "errorType", fmt.Sprintf("%T", err))
	}
}

func (s *Server) newWorkflowService() *workflow.Service {
	return workflow.NewService(workflow.Options{
		DB:               s.DB,
		CredentialKey:    s.options.Delivery.CredentialKey,
		VersionService:   s.Versions,
		SiteService:      s.Sites,
		ExecutionService: s.Execution,
		Routes:           s.Routes,
		ProjectAuth:      s.IAM.Project,
		ActorAuth:        s.IAM.Actor,
		VerifyHosts: func(ctx context.Context, envID string, hosts []string) error {
			db, err := s.Envs.Open(ctx, envID)
			if err != nil {
				return err
			}
			return node.RequireHostsInEnvironment(ctx, db, envID, hosts)
		},
	})
}

func (s *Server) NotificationService() *notification.Service {
	return &notification.Service{
		DB: s.DB, IAM: s.IAM, CredentialKey: s.options.Delivery.CredentialKey,
		Policy: func(ctx context.Context, tx *sql.Tx) (outbound.OutboundPolicy, error) {
			if tx != nil {
				return environment.ReadOutboundPolicyTx(ctx, tx)
			}
			return environment.ReadOutboundPolicyStrict(ctx, s.DB)
		},
		CheckSource: observe.LockNotificationCheck, ScheduleSource: flow.LockNotificationSchedule,
	}
}

func (s *Server) ObserveService() *observe.Service {
	return &observe.Service{
		PrecheckMaxAge: s.Sites.EffectivePrecheckMaxAge,
		Trends: executions.TrendService{
			InEnvironment:  store.InEnvironment,
			CheckJobPrefix: ops.ServiceCheckFingerprintPrefix,
		},
		DB:          s.DB,
		OpenEnvDB:   s.Envs.Open,
		Routes:      s.Routes,
		ProjectAuth: s.IAM.Project,
		ActorAuth:   s.IAM.Actor,
		NodeCheckRunner: func(ctx context.Context, env, actor string, def observe.CheckDefinition, hosts []string, triggerType, triggerRef string) (observe.CheckRun, error) {
			return s.EngineeringService().RunNodeServiceCheck(ctx, env, actor, def, hosts, triggerType, triggerRef)
		},
	}
}

func (s *Server) UpgradeService() *upgrade.Service {
	return &upgrade.Service{
		DB:               s.DB,
		Source:           s.options.Upgrade,
		AccountAdmin:     s.IAM.AccountAdmin,
		LockLocalSession: iam.LockLocalSession,
	}
}
