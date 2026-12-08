package main

import (
	"strconv"
	"strings"

	"hiops/internal/conf"
	"hiops/internal/configcenter"
	"hiops/internal/delivery"
	"hiops/internal/deploy"
	"hiops/internal/node"
	"hiops/internal/objectstore"
	"hiops/internal/platform"
	"hiops/internal/upgrade"
)

func configuredPlatform(cfg conf.Config, sec conf.Secrets) (platform.Options, error) {
	if err := objectstore.ValidateCredentialKey(sec.CredentialKey); err != nil {
		return platform.Options{}, err
	}
	sm4WorkKey, err := objectstore.ParseSM4WorkKey(sec.SM4WorkKey)
	if err != nil {
		return platform.Options{}, err
	}
	encryptAlg := strings.ToLower(strings.TrimSpace(cfg.Security.EncryptAlgorithm))
	encryptUseSM4 := encryptAlg == "sm4"
	auditSigner, err := platform.ParseAuditSigner(sec.AuditHMACKey, cfg.Audit.GMHMACEnabled, sec.AuditGMHMACKey)
	if err != nil {
		return platform.Options{}, err
	}
	node.ConfigureSaltErrorKeywords(cfg.Exec.SaltErrorKeywords)

	logDays := ""
	if cfg.Audit.OperationLogDays > 0 {
		logDays = strconv.Itoa(cfg.Audit.OperationLogDays)
	}
	archiveMonths := ""
	if cfg.Delivery.ParameterArchiveMonths > 0 {
		archiveMonths = strconv.Itoa(cfg.Delivery.ParameterArchiveMonths)
	}
	maintenance, err := platform.ParseMaintenanceOptions(cfg.Maintenance.Timezone, logDays, archiveMonths)
	if err != nil {
		return platform.Options{}, err
	}

	t := cfg.Transition
	sendAPIRules, err := deploy.ParseSendAPIRegistry(sec.SendAPIAllowlist)
	if err != nil {
		return platform.Options{}, err
	}
	stackStatusRules, err := platform.ParseStackStatusRegistrations(t.StackStatusRegistrations)
	if err != nil {
		return platform.Options{}, err
	}
	appDeploy, err := deploy.WithStackOpsCommands(nil, t.StackOpsCommands)
	if err != nil {
		return platform.Options{}, err
	}
	if err := delivery.ValidateRegistryCACert(sec.KittingRegistryCACertPEM); err != nil {
		return platform.Options{}, err
	}
	if err := platform.ValidateUpstreams(t.Upstreams); err != nil {
		return platform.Options{}, err
	}

	var defaultStore objectstore.ObjectStore
	if t.ObjectStoreActive() {
		defaultStore = objectstore.ObjectStore{
			Endpoint:         strings.TrimSpace(t.ObjectStoreEndpoint),
			DefaultBucket:    strings.TrimSpace(t.ObjectStoreBucket),
			AccessKey:        sec.ObjectStoreAccessKey,
			SecretKey:        sec.ObjectStoreSecretKey,
			Region:           strings.TrimSpace(t.ObjectStoreRegion),
			SignatureVersion: strings.TrimSpace(t.ObjectStoreSignature),
		}
		if err := defaultStore.ValidateOptional("HIOPS_TRANSITION_OBJECT_STORE"); err != nil {
			return platform.Options{}, err
		}
	}

	options := platform.Options{
		EnrollmentAgentBinary: cfg.Server.AgentBinary,
		SoftwarePackageRoot:   cfg.Software.PackageRoot,
		StackStatusRules:      stackStatusRules,
		SendAPIRules:          sendAPIRules,
		AppDeploy:             appDeploy,
		Maintenance:           maintenance,
		Upgrade:               upgrade.Source{Directory: cfg.Upgrade.Dir, TrustedDigest: cfg.Upgrade.Digest},
		EnvironmentDSN:        sec.DatabaseURL,
		Delivery: delivery.Options{
			TemplateTargetDir:                strings.TrimSpace(t.DeliveryTemplateTargetDir),
			TemplateTargetBucket:             strings.TrimSpace(t.DeliveryTemplateTargetBucket),
			CredentialKey:                    sec.CredentialKey,
			Storage:                          defaultStore,
			VersionSourceDir:                 cfg.Delivery.KitRoot,
			ParameterImportSourceID:          strings.TrimSpace(t.DeliveryParameterSourceID),
			VersionSourceBucket:              strings.TrimSpace(t.DeliverySourceBucket),
			KittingRegistryURL:               strings.TrimSpace(t.KittingRegistryURL),
			KittingRegistryNamespace:         strings.TrimSpace(t.KittingRegistryNamespace),
			KittingRegistryAuth:              sec.KittingRegistries,
			KittingRegistryCACertPEM:         sec.KittingRegistryCACertPEM,
			KittingRegistryAllowInsecureHTTP: t.KittingRegistryAllowInsecureHTTP,
			ImportPathKeyword:                strings.TrimSpace(t.ImportPathKeyword),
			ImportDayCount:                   t.ImportDayCount,
		},
		ConfigCenter:  configcenter.Options{WorkKey: sec.ConfigWorkKey},
		SM4WorkKey:    sm4WorkKey,
		EncryptUseSM4: encryptUseSM4,
		AuditSigner:   auditSigner,
		LegacyProject: strings.TrimSpace(t.InstalledEnvironment),
		LegacyAppID:   strings.TrimSpace(t.InstalledAppID),
		Upstreams:     strings.TrimSpace(t.Upstreams),
		AdminPassword: sec.InitialAdminPassword,
		SecureCookie:  cfg.Server.SecureCookie,
	}
	options.Software.AllowManualUpload = cfg.Software.ManualUpload
	if t.SoftwareObjectStoreActive() {
		softwareStore := objectstore.ObjectStore{
			Endpoint:         strings.TrimSpace(t.SoftwareObjectStoreEndpoint),
			DefaultBucket:    strings.TrimSpace(t.SoftwareObjectStoreBucket),
			AccessKey:        sec.SoftwareObjectStoreAccessKey,
			SecretKey:        sec.SoftwareObjectStoreSecretKey,
			Region:           strings.TrimSpace(t.SoftwareObjectStoreRegion),
			SignatureVersion: strings.TrimSpace(t.SoftwareObjectStoreSignature),
		}
		if err := softwareStore.ValidateOptional("HIOPS_TRANSITION_SOFTWARE_OBJECT_STORE"); err != nil {
			return platform.Options{}, err
		}
		if softwareStore.Endpoint != "" {
			repo := objectstore.Repository{Store: softwareStore, ManualUpload: cfg.Software.ManualUpload}
			if sources := strings.TrimSpace(t.SoftwareSources); sources != "" {
				repo.Sources = strings.Split(sources, ",")
			}
			options.Software.DeleteObject = repo.DeleteObject
		}
	}
	if err := options.ConfigureConfigEnvironmentWorkKeys(sec.ConfigEnvWorkKeys); err != nil {
		return platform.Options{}, err
	}
	if err := options.Upgrade.Validate(); err != nil {
		return platform.Options{}, err
	}
	return options, nil
}
