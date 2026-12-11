package cli

import (
	"strings"

	"hiops/internal/app"
	"hiops/internal/audit"
	"hiops/internal/conf"
	"hiops/internal/configcenter"

	"hiops/internal/delivery/wire"
	"hiops/internal/deploy/stackops"
	"hiops/internal/keyring"
	"hiops/internal/software"
	"hiops/internal/upgrade"
)

func ConfiguredPlatform(cfg conf.Config, sec conf.Secrets) (app.Options, error) {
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

	t := cfg.Transition
	stackStatusRules, err := stackops.ParseStackStatusRegistrations(t.StackStatusRegistrations)
	if err != nil {
		return app.Options{}, err
	}

	software.SetStagingDirectory(cfg.Software.StageDir)

	options := app.Options{
		EnrollmentAgentBinary: cfg.Server.AgentBinary,
		SoftwarePackageRoot:   cfg.Software.PackageRoot,
		SoftwareStageDir:      strings.TrimSpace(cfg.Software.StageDir),
		StackStatusRules:      stackStatusRules,
		Upgrade:               upgrade.Source{Directory: cfg.Upgrade.Dir, TrustedDigest: cfg.Upgrade.Digest},
		EnvironmentDSN:        sec.DatabaseURL,
		Delivery: wire.Options{
			CredentialKey:    sec.CredentialKey,
			VersionSourceDir: cfg.Delivery.KitRoot,
		},
		ConfigCenter:  configcenter.Options{WorkKey: sec.ConfigWorkKey},
		SM4WorkKey:    sm4WorkKey,
		EncryptUseSM4: encryptUseSM4,
		AuditSigner:   auditSigner,
		LegacyProject: strings.TrimSpace(t.InstalledEnvironment),
		LegacyAppID:   strings.TrimSpace(t.InstalledAppID),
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
