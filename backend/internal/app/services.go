package app

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"hiops/internal/cmdb/definition"
	"hiops/internal/delivery/engineering"
	"hiops/internal/delivery/k8s"
	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	deployapi "hiops/internal/deploy/api"
	"hiops/internal/deploy/apicall"
	depstack "hiops/internal/deploy/stack"
	"hiops/internal/deploy/stackops"
	"hiops/internal/environment"
	"hiops/internal/execution"
	"hiops/internal/flow"
	"hiops/internal/gateway"
	"hiops/internal/iam"
	"hiops/internal/node"
	"hiops/internal/node/enroll"
	"hiops/internal/notification"
	"hiops/internal/observe"
	"hiops/internal/ops"
	"hiops/internal/ops/executions"
	"hiops/internal/outbound"
	"hiops/internal/release"
	"hiops/internal/store"
	"hiops/internal/upgrade"
	"net/http"
	"net/url"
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
		DispatchTargets:        ops.DispatchBasicJobTx,
		RunNodeServiceCheck:    s.EngineeringService().RunNodeServiceCheck,
		SelectMemberSteps:      deployapi.StackOpsMemberSteps,
		ReadStackSharedParams:  deployapi.StackOpsSharedParams,
		SharedParamKeys:        deployapi.StackOpsParamKeys,
		GetTemplateStackOpsTx:  depstack.GetTemplateStackOpsTx,
		SaveTemplateStackOpsTx: depstack.SaveTemplateStackOpsTx,
		RecordExternalChange:   s.Sites.RecordExternalChangeIfTracked,
	}
}

func (s *Server) ReleaseService() *release.Service {
	return &release.Service{
		DB: s.DB,

		Routes:              s.Routes,
		SoftwarePackageRoot: s.options.SoftwarePackageRoot,
		CredentialKey:       s.options.Delivery.CredentialKey,
		ProjectAuth:         s.IAM.Project,
		RecordAgentInventory: func(w http.ResponseWriter, r *http.Request) {
			s.NodeService().RecordReleaseAgentInventory(w, r)
		},
		NodeBusyCheck: func(ctx context.Context, tx *sql.Tx, nodeID string) (bool, error) {
			inFlight, err := node.NodeLifecycleInFlight(ctx, tx, nodeID)
			if err != nil || inFlight {
				return inFlight, err
			}
			return enroll.ProvisionInFlight(ctx, tx, nodeID)
		},
		RequireHosts: func(ctx context.Context, tx *sql.Tx, envID string, hosts []string) error {
			return node.RequireHostsInEnvironment(ctx, tx, envID, hosts)
		},
		RecordInventoryChangeTx: s.Sites.RecordExternalChangeIfTrackedTx,
	}
}

func (s *Server) FlowService() *flow.Service {
	return &flow.Service{DB: s.DB, Routes: s.Routes, ProjectAuth: s.IAM.Project, Releases: s.ReleaseService()}
}

func (s *Server) GatewayService() *gateway.NativeService {
	return &gateway.NativeService{
		DB:        s.DB,
		Routes:    s.Routes,
		TLSConfig: s.options.GatewayUpstreamTLS,
		DefaultUpstreams: func(ctx context.Context, envID string) map[string]*url.URL {
			return environment.ResolveUpstreamDefaults(ctx, s.DB, envID)
		},
		ProjectAuth: s.IAM.Project,
	}
}

func (s *Server) newExecutionService() *execution.Service {
	reg := execution.NewRegistry()
	execution.RegisterBuiltins(reg, s.buildExecutionAdapter())
	reg.MustRegister(&apicall.Platform{DB: s.DB, Key: s.options.Delivery.CredentialKey, Send: apicall.SendHTTPS})
	reg.MustRegister(&k8s.ContainerDeployExecutor{
		DB:                s.DB,
		CredentialKey:     s.options.Delivery.CredentialKey,
		SiteService:       s.Sites,
		LoadParamSnapshot: s.snapshotParams,
	})
	return execution.NewService(execution.Options{
		DB:               s.DB,
		Registry:         reg,
		Routes:           s.Routes,
		ProjectAuth:      s.IAM.Project,
		OnTargetTerminal: s.targetFinishedTx,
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
func (s *Server) targetFinishedTx(ctx context.Context, tx *sql.Tx, run execution.Run, step execution.Step, target execution.Target) error {
	if deliveryRun(run) {
		return s.Workflows.ApplyTargetResultTx(ctx, tx, run, step, target)
	}
	if target.TargetKind != execution.TargetHost || target.Status == execution.StatusSkipped || target.Status == execution.StatusCancelled {
		return nil
	}
	source := "ops_job"
	if run.Kind == execution.KindTemplate {
		source = "deploy_stack"
	}
	summary := cmp.Or(strings.TrimSpace(run.Name), strings.TrimSpace(step.Name))
	return s.Sites.RecordExternalChangeIfTrackedTx(ctx, tx, run.EnvID, target.TargetKey, source, run.ID, summary, run.Actor)
}

func (s *Server) newVersionService() *version.Service {
	return version.NewService(version.Options{
		DB:                s.DB,
		KitRoot:           s.options.Delivery.VersionSourceDir,
		ArtifactStoreRoot: s.options.SoftwarePackageRoot,
		Routes:            s.Routes,
		AccountAdmin:      s.IAM.AccountAdmin,
		ActorAuth:         s.IAM.Actor,
		ProjectAuth:       s.IAM.Project,
		OnVersionImported: func(ctx context.Context, pv version.ProductVersion, actorID string) error {
			return errors.Join(k8s.ProposeManifestsOnVersionImport(ctx, s.DB, pv, actorID), s.syncVersionTemplatesOnImport(ctx, pv, actorID))
		},
		OnVersionEnvSync: s.SyncVersionTemplatesForEnv,
	})
}

func (s *Server) newSiteService() *site.Service {
	sites := site.NewService(site.Options{
		DB:             s.DB,
		CredentialKey:  s.options.Delivery.CredentialKey,
		VersionService: s.Versions,
		PrecheckMaxAge: s.options.Delivery.PrecheckMaxAge,
		Routes:         s.Routes,
		ProjectAuth:    s.IAM.Project,
		OpenEnvDB:      s.Envs.Open,
		GroupHosts: func(ctx context.Context, envID string) (map[string][]string, error) {
			db, err := s.Envs.Open(ctx, envID)
			if err != nil {
				return nil, err
			}
			return definition.GroupHosts(ctx, db, envID)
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
	verID := strings.TrimSpace(versionID)
	if verID == "" && strings.TrimSpace(product) != "" {
		_ = s.DB.QueryRowContext(ctx, `SELECT id FROM delivery_product_versions WHERE product=$1 AND status='ready' ORDER BY created_at DESC LIMIT 1`, strings.TrimSpace(product)).Scan(&verID)
	}
	if verID == "" {
		return
	}
	pv, err := s.Versions.GetVersion(ctx, verID)
	if err != nil {
		return
	}
	bound := make(map[string]bool, len(bindings))
	for _, b := range bindings {
		bound[strings.TrimSpace(b.ServiceName)] = true
	}
	for _, sv := range pv.Services {
		if !bound[sv.Name] || (sv.DeployMode != "container" && strings.TrimSpace(sv.ContainerManifest) == "") {
			continue
		}
		var existingCnt int
		_ = s.DB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_k8s_manifest_revisions WHERE environment_id=$1 AND service_name=$2`, envID, sv.Name).Scan(&existingCnt)
		if existingCnt > 0 {
			continue
		}
		_, content, _, ferr := version.LoadVersionFileContent(ctx, s.DB, pv.ID, sv.Name, "container_manifest")
		if ferr == nil && strings.TrimSpace(content) != "" {
			_, _, _ = k8s.CreateVersionProposal(ctx, s.DB, envID, sv.Name, pv.ID, pv.Version, content, actorID)
		}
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
			return node.RequireHostsInEnvironment(ctx, s.DB, envID, hosts, db)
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
			InEnvironment: store.InEnvironment,
			Jobs:          ops.VisitStandaloneJobsTx,
			Checks:        observe.VisitCheckRunsTx,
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
