package main

import (
	"strconv"
	"strings"

	"hiops/internal/conf"
	"hiops/internal/legacyconfigcenter"
	"hiops/internal/legacydelivery"
	"hiops/internal/legacyobject"
	"hiops/internal/legacysystem"
	"hiops/internal/platform"
	"hiops/internal/upgradeartifact"
)

func configuredPlatform(cfg conf.Config, sec conf.Secrets) (platform.Options, error) {
	if err := legacyobject.ValidateCredentialKey(sec.CredentialKey); err != nil {
		return platform.Options{}, err
	}
	sm4WorkKey, err := legacyobject.ParseSM4WorkKey(sec.SM4WorkKey)
	if err != nil {
		return platform.Options{}, err
	}
	encryptAlg := strings.ToLower(strings.TrimSpace(cfg.Security.EncryptAlgorithm))
	encryptUseSM4 := encryptAlg == "sm4"
	auditSigner, err := platform.ParseAuditSigner(sec.AuditHMACKey, cfg.Audit.GMHMACEnabled, sec.AuditGMHMACKey)
	if err != nil {
		return platform.Options{}, err
	}
	legacysystem.ConfigureSaltErrorKeywords(cfg.Exec.SaltErrorKeywords)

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

	options := platform.Options{
		EnrollmentAgentBinary: cfg.Server.AgentBinary,
		SoftwarePackageRoot:   cfg.Software.PackageRoot,
		Maintenance:           maintenance,
		Upgrade:               upgradeartifact.Source{Directory: cfg.Upgrade.Dir, TrustedDigest: cfg.Upgrade.Digest},
		EnvironmentDSN:        sec.DatabaseURL,
		Delivery: legacydelivery.Options{
			CredentialKey:    sec.CredentialKey,
			VersionSourceDir: cfg.Delivery.KitRoot,
		},
		ConfigCenter:  legacyconfigcenter.Options{WorkKey: sec.ConfigWorkKey},
		SM4WorkKey:    sm4WorkKey,
		EncryptUseSM4: encryptUseSM4,
		AuditSigner:   auditSigner,
		AdminPassword: sec.InitialAdminPassword,
		SecureCookie:  cfg.Server.SecureCookie,
	}
	options.Software.AllowManualUpload = cfg.Software.ManualUpload
	if err := options.ConfigureConfigEnvironmentWorkKeys(sec.ConfigEnvWorkKeys); err != nil {
		return platform.Options{}, err
	}
	if err := options.Upgrade.Validate(); err != nil {
		return platform.Options{}, err
	}
	return options, nil
}
