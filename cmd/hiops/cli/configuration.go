package cli

import (
	"strings"
	"time"

	"hiops/internal/app"
	"hiops/internal/audit"
	"hiops/internal/conf"
	"hiops/internal/configcenter"

	"hiops/internal/delivery/wire"
	"hiops/internal/keyring"
	"hiops/internal/software"
	"hiops/internal/upgrade"
)

func ConfiguredPlatformForTest(cfg conf.Config, sec conf.Secrets) (app.Options, error) {
	return configuredPlatform(cfg, sec)
}

func configuredPlatform(cfg conf.Config, sec conf.Secrets) (app.Options, error) {
	if err := keyring.ValidateCredentialKey(sec.CredentialKey); err != nil {
		return app.Options{}, err
	}
	sm4WorkKey, err := keyring.ParseSM4WorkKey(sec.SM4WorkKey)
	if err != nil {
		return app.Options{}, err
	}
	encryptAlg := strings.ToLower(strings.TrimSpace(cfg.Security.EncryptAlgorithm))
	encryptUseSM4 := encryptAlg == "sm4"
	auditSigner, err := audit.ParseAuditSigner(sec.AuditHMACKey, cfg.Audit.GMHMACEnabled, sec.AuditGMHMACKey)
	if err != nil {
		return app.Options{}, err
	}

	software.SetStagingDirectory(cfg.Software.StageDir)

	options := app.Options{
		EnrollmentAgentBinary: cfg.Server.AgentBinary,
		SoftwarePackageRoot:   cfg.Software.PackageRoot,
		SoftwareStageDir:      strings.TrimSpace(cfg.Software.StageDir),
		Upgrade:               upgrade.Source{Directory: cfg.Upgrade.Dir, TrustedDigest: cfg.Upgrade.Digest},
		EnvironmentDSN:        sec.DatabaseURL,
		Delivery: wire.Options{
			CredentialKey:        sec.CredentialKey,
			VersionSourceDir:     cfg.Delivery.KitRoot,
			ObjectStoreCacheRoot: wire.ObjectStoreCacheRootFromStageDir(cfg.Software.StageDir),
			PrecheckMaxAge:       parseDurationDefault(cfg.Delivery.PrecheckMaxAge, 24*time.Hour),
		},
		ConfigCenter:  configcenter.Options{WorkKey: sec.ConfigWorkKey},
		SM4WorkKey:    sm4WorkKey,
		EncryptUseSM4: encryptUseSM4,
		AuditSigner:   auditSigner,
		AdminPassword: sec.InitialAdminPassword,
		SecureCookie:  cfg.Server.SecureCookie,
	}
	if err := options.ConfigureConfigEnvironmentWorkKeys(sec.ConfigEnvWorkKeys); err != nil {
		return app.Options{}, err
	}
	if err := options.Upgrade.Validate(); err != nil {
		return app.Options{}, err
	}
	return options, nil
}

func parseDurationDefault(raw string, def time.Duration) time.Duration {
	if d, err := time.ParseDuration(strings.TrimSpace(raw)); err == nil && d > 0 {
		return d
	}
	return def
}
