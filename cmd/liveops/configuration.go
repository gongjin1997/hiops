package main

import (
	"database/sql"
	"errors"
	"os"
	"strconv"
	"strings"

	"liveops/internal/gaiaprovider"
	"liveops/internal/iacprovider"
	"liveops/internal/legacyagent"
	"liveops/internal/legacyappmodel"
	"liveops/internal/legacycmdb"
	"liveops/internal/legacyconfigcenter"
	"liveops/internal/legacydelivery"
	"liveops/internal/legacyobject"
	"liveops/internal/legacysoftware"
	"liveops/internal/legacysystem"
	"liveops/internal/platform"
	"liveops/internal/upgradeartifact"
)

func configuredAppDeploy() (*legacyappmodel.Provider, error) {
	appDeploy, err := legacyappmodel.NewProvider(os.Getenv("LIVEOPS_APPDEPLOY_REPORT_URL"), os.Getenv("LIVEOPS_APPDEPLOY_DISPATCH_URL"), os.Getenv("LIVEOPS_APPDEPLOY_PROVIDER_TOKEN"), os.Getenv("LIVEOPS_CREDENTIAL_KEY"))
	if err != nil {
		return nil, err
	}
	appDeploy, err = legacyappmodel.WithCloudRuntime(appDeploy, os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_RUNTIME_URL"),
		os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_TOKEN_KEY"), legacyappmodel.CloudCatalogSettings{
			AttachmentListKey:     os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_ATTACHMENT_LIST_KEY"),
			AttachmentDownloadKey: os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_ATTACHMENT_DOWNLOAD_KEY"),
			AttachmentBucket:      os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_ATTACHMENT_BUCKET"),
			AttachmentRoot:        os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_ATTACHMENT_ROOT"),
			SubscriptionReportURL: os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_SUBSCRIPTION_REPORT_URL"),
			SaltAPIKey:            os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_SALT_API_KEY"),
			SaltLoginKey:          os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_SALT_LOGIN_KEY"),
			SaltMasterAppID:       os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_SALT_MASTER_APP_ID"),
			SaltScriptRoot:        os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_SALT_SCRIPT_ROOT"),
			SaltFileRoot:          os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_SALT_FILE_ROOT"),
			SaltCommands:          os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_SALT_COMMANDS"),
			ImageKey:              os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_IMAGE_KEY"),
			FlavorTypesKey:        os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_FLAVOR_TYPES_KEY"),
			FlavorsKey:            os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_FLAVORS_KEY"),
			RoleListKey:           os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_ROLE_LIST_KEY"),
			RolePreflight:         os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_ROLE_PREFLIGHT"),
			CommissionSwitchKey:   os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_COMMISSION_SWITCH_KEY"),
			CommissionIssuerID:    os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_COMMISSION_ISSUER_ID"),
			CommissionProjects:    os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_COMMISSION_PROJECTS"),
			HWCVPCKey:             os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_HWC_VPC_KEY"),
			HWCSubnetKey:          os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_HWC_SUBNET_KEY"),
			HWCProject:            os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_HWC_PROJECT"),
			HWCRegion:             os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_HWC_REGION"),
			HWCECSKey:             os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_HWC_ECS_KEY"),
			HWCJobKey:             os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_HWC_JOB_KEY"),
			HWCReportKey:          os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_HWC_REPORT_KEY"),
			HWCAdminPassword:      os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_HWC_ECS_ADMIN_PASS"),
			EC2CreateKey:          os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_EC2_CREATE_KEY"),
			EC2JobKey:             os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_EC2_JOB_KEY"),
			EC2DetailKey:          os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_EC2_DETAIL_KEY"),
			MasterSaveKey:         os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_MASTER_SAVE_KEY"),
			MasterQueryKey:        os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_MASTER_QUERY_KEY"),
			MasterAPIPattern:      os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_MASTER_API_PATTERN"),
			TenantCMDBReportKey:   os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_TENANT_CMDB_REPORT_KEY"),
			EC2ReportKey:          os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_EC2_REPORT_KEY"),
			EC2ReportAppID:        os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_EC2_REPORT_APP_ID"),
			EC2ReportEnterprise:   os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_EC2_REPORT_ENTERPRISE"),
			EC2MasterQueryKey:     os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_EC2_MASTER_QUERY_KEY"),
			EC2MasterAppID:        os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_EC2_MASTER_APP_ID"),
			AccountAuthKey:        os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_ACCOUNT_AUTH_KEY"),
			AccountAuthToken:      os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_ACCOUNT_AUTH_TOKEN"),
			AccountAuthProjects:   os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_ACCOUNT_AUTH_PROJECTS"),
			AccountAuthOperations: os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_ACCOUNT_AUTH_OPERATIONS"),
			OrderCreateKey:        os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_ORDER_CREATE_KEY"),
			OrderAccountID:        os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_ORDER_ACCOUNT_ID"),
			DefaultCloud:          os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_DEFAULT_PROVIDER"),
			Environment:           os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_HIC_ENV"),
			HICRegion:             os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_HIC_REGION"),
		})
	if err != nil {
		return nil, err
	}
	return legacyappmodel.WithSubscriptionIngress(appDeploy, os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_SUBSCRIPTION_INGRESS"))
}

func configuredPlatform(db *sql.DB, dsn string) (platform.Options, *legacyconfigcenter.RuntimeClient, error) {
	directBasement, err := platform.DecodeDirectBasement(os.Getenv("LIVEOPS_AGENT_DIRECT_BASEMENT"))
	if err != nil {
		return platform.Options{}, nil, err
	}
	workKey := os.Getenv("LIVEOPS_CONFIG_WORK_KEY")
	switch len(workKey) {
	case 0, 16, 24, 32:
	default:
		return platform.Options{}, nil, errors.New("LIVEOPS_CONFIG_WORK_KEY 必须为空或为 16、24、32 字节的 AES 工作密钥")
	}
	if err := legacyobject.ValidateCredentialKey(os.Getenv("LIVEOPS_CREDENTIAL_KEY")); err != nil {
		return platform.Options{}, nil, err
	}
	sm4WorkKey, err := legacyobject.ParseSM4WorkKey(os.Getenv("LIVEOPS_SM4_WORK_KEY"))
	if err != nil {
		return platform.Options{}, nil, err
	}
	encryptAlg := strings.ToLower(strings.TrimSpace(os.Getenv("LIVEOPS_ENCRYPT_ALGORITHM")))
	if encryptAlg != "" && encryptAlg != "aes" && encryptAlg != "sm4" {
		return platform.Options{}, nil, errors.New("LIVEOPS_ENCRYPT_ALGORITHM 仅支持 aes 或 sm4")
	}
	encryptUseSM4 := encryptAlg == "sm4"
	if encryptUseSM4 && len(sm4WorkKey) == 0 {
		return platform.Options{}, nil, errors.New("启用 SM4 加密算法时必须配置 LIVEOPS_SM4_WORK_KEY")
	}
	gmHmacRaw := strings.ToLower(strings.TrimSpace(os.Getenv("LIVEOPS_AUDIT_GM_HMAC_ENABLED")))
	if gmHmacRaw != "" && gmHmacRaw != "true" && gmHmacRaw != "false" && gmHmacRaw != "1" && gmHmacRaw != "0" {
		return platform.Options{}, nil, errors.New("LIVEOPS_AUDIT_GM_HMAC_ENABLED 仅支持 true 或 false")
	}
	auditSigner, err := platform.ParseAuditSigner(os.Getenv("LIVEOPS_AUDIT_HMAC_KEY"), gmHmacRaw == "true" || gmHmacRaw == "1", os.Getenv("LIVEOPS_AUDIT_GM_HMAC_KEY"))
	if err != nil {
		return platform.Options{}, nil, err
	}
	legacysystem.ConfigureSaltErrorKeywords(os.Getenv("LIVEOPS_SALT_ERROR_KEYWORDS"))
	appDeploy, err := configuredAppDeploy()
	if err != nil {
		return platform.Options{}, nil, err
	}
	dnsReaders, err := legacyappmodel.DecodeHistoricalDNSReaders(os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_HISTORICAL_DNS_READERS"))
	if err != nil {
		return platform.Options{}, nil, err
	}
	gaussReaders, err := legacyappmodel.DecodeHistoricalGaussReaders(os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_HISTORICAL_GAUSS_READERS"))
	if err != nil {
		return platform.Options{}, nil, err
	}
	csbReaders, err := legacyappmodel.DecodeCSBOrderReaders(os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_CSB_ORDER_READERS"))
	if err != nil {
		return platform.Options{}, nil, err
	}
	tenantProviders, err := legacyappmodel.DecodeTenantResourceProviders(os.Getenv("LIVEOPS_APPDEPLOY_CLOUD_TENANT_PROVIDERS"))
	if err != nil {
		return platform.Options{}, nil, err
	}
	heartbeatProviders, err := legacyagent.DecodeHeartbeatProviders(os.Getenv("LIVEOPS_AGENT_HEARTBEAT_PROVIDERS"))
	if err != nil {
		return platform.Options{}, nil, err
	}
	ec2Providers, err := legacyappmodel.DecodeModelEC2Providers(os.Getenv("LIVEOPS_APPDEPLOY_EC2_PROVIDERS"))
	if err != nil {
		return platform.Options{}, nil, err
	}
	elbProviders, err := legacyappmodel.DecodeELBCreateProviders(os.Getenv("LIVEOPS_APPDEPLOY_ELB_CREATE_PROVIDERS"))
	if err != nil {
		return platform.Options{}, nil, err
	}
	aclProviders, err := legacyappmodel.DecodeACLProviders(os.Getenv("LIVEOPS_APPDEPLOY_ACL_PROVIDERS"))
	if err != nil {
		return platform.Options{}, nil, err
	}
	dnsBindProviders, err := legacyappmodel.DecodeDNSBindProviders(os.Getenv("LIVEOPS_APPDEPLOY_DNS_BIND_PROVIDERS"))
	if err != nil {
		return platform.Options{}, nil, err
	}
	gaussOpProviders, err := legacyappmodel.DecodeGaussOpProviders(os.Getenv("LIVEOPS_APPDEPLOY_GAUSS_OP_PROVIDERS"))
	if err != nil {
		return platform.Options{}, nil, err
	}
	csbStacks, err := legacyappmodel.DecodeCSBStackProviders(os.Getenv("LIVEOPS_APPDEPLOY_CSB_STACK_PROVIDERS"))
	if err != nil {
		return platform.Options{}, nil, err
	}
	ecsProviders, err := legacyappmodel.DecodeECSProviders(os.Getenv("LIVEOPS_APPDEPLOY_ECS_PROVIDERS"))
	if err != nil {
		return platform.Options{}, nil, errors.New("LIVEOPS_APPDEPLOY_ECS_PROVIDERS 环境登记无效")
	}
	eksProviders, err := legacyappmodel.DecodeEKSProviders(os.Getenv("LIVEOPS_APPDEPLOY_EKS_PROVIDERS"))
	if err != nil {
		return platform.Options{}, nil, errors.New("LIVEOPS_APPDEPLOY_EKS_PROVIDERS 环境登记无效")
	}
	componentProviders, err := legacyappmodel.DecodeComponentProviders(os.Getenv("LIVEOPS_APPDEPLOY_COMPONENT_PROVIDERS"))
	if err != nil {
		return platform.Options{}, nil, errors.New("LIVEOPS_APPDEPLOY_COMPONENT_PROVIDERS 环境登记无效")
	}
	ecrProviders, err := legacyappmodel.DecodeECRProviders(os.Getenv("LIVEOPS_APPDEPLOY_ECR_PROVIDERS"))
	if err != nil {
		return platform.Options{}, nil, errors.New("LIVEOPS_APPDEPLOY_ECR_PROVIDERS 环境登记无效")
	}
	xacProviders, err := legacyappmodel.DecodeXACProviders(os.Getenv("LIVEOPS_APPDEPLOY_XAC_PROVIDERS"))
	if err != nil {
		return platform.Options{}, nil, err
	}
	masterReports, err := legacyappmodel.DecodeMasterReportProviders(os.Getenv("LIVEOPS_APPDEPLOY_MASTER_REPORT_PROVIDERS"))
	if err != nil {
		return platform.Options{}, nil, err
	}
	runtimeGlobalProviders, err := legacyappmodel.DecodeRuntimeGlobalParameterProviders(os.Getenv("LIVEOPS_APPDEPLOY_RUNTIME_GLOBAL_PARAMETER_PROVIDERS"))
	if err != nil {
		return platform.Options{}, nil, err
	}
	infra, err := iacprovider.New(os.Getenv("LIVEOPS_IAC_ENDPOINT"), os.Getenv("LIVEOPS_IAC_TOKEN"))
	if err != nil {
		return platform.Options{}, nil, err
	}
	infraByEnv, err := iacprovider.DecodeEnvironments(os.Getenv("LIVEOPS_IAC_PROVIDERS"))
	if err != nil {
		return platform.Options{}, nil, err
	}
	engineeringHistory, err := platform.DecodeEngineeringHistory(os.Getenv("LIVEOPS_ENGINEERING_HISTORY"))
	if err != nil {
		return platform.Options{}, nil, err
	}
	infra = infra.WithScope(os.Getenv("LIVEOPS_IAC_APP_ID"), os.Getenv("LIVEOPS_IAC_TENANT"))
	gaiaHosts := gaiaprovider.HostReader{
		URL: os.Getenv("LIVEOPS_CMDB_GAIA_HOSTS_URL"), AppKey: os.Getenv("LIVEOPS_CMDB_GAIA_APP_KEY"),
		HWID: os.Getenv("LIVEOPS_CMDB_GAIA_HW_ID"), HWKey: os.Getenv("LIVEOPS_CMDB_GAIA_HW_APP_KEY"),
	}
	if err = gaiaHosts.Validate(); err != nil {
		return platform.Options{}, nil, err
	}
	gaiaHostsByEnv, err := gaiaprovider.DecodeHostEnvironments(os.Getenv("LIVEOPS_CMDB_GAIA_PROVIDERS"))
	if err != nil {
		return platform.Options{}, nil, err
	}
	maintenance, err := platform.ParseMaintenanceOptions(os.Getenv("LIVEOPS_MAINTENANCE_TIMEZONE"), os.Getenv("LIVEOPS_OPERATION_LOG_DAYS"), os.Getenv("LIVEOPS_PARAMETER_ARCHIVE_MONTHS"))
	if err != nil {
		return platform.Options{}, nil, err
	}
	fileRules, err := legacyappmodel.ParseIACFileRegistry(os.Getenv("LIVEOPS_IAC_FILE_REGISTRATIONS"))
	if err != nil {
		return platform.Options{}, nil, err
	}
	scriptRules, err := legacyappmodel.ParseIACScriptRegistry(os.Getenv("LIVEOPS_IAC_SCRIPT_REGISTRATIONS"))
	if err != nil {
		return platform.Options{}, nil, err
	}
	sendAPIRules, err := legacyappmodel.ParseSendAPIRegistry(os.Getenv("LIVEOPS_APPDEPLOY_SEND_API_ALLOWLIST"))
	if err != nil {
		return platform.Options{}, nil, err
	}
	stackStatusRules, err := platform.ParseStackStatusRegistrations(os.Getenv("LIVEOPS_STACK_STATUS_REGISTRATIONS"))
	if err != nil {
		return platform.Options{}, nil, err
	}
	kittingCACert, err := loadOptionalInlineOrFilePEM(os.Getenv("LIVEOPS_KITTING_REGISTRY_CA_CERT"))
	if err != nil {
		return platform.Options{}, nil, err
	}
	if err := legacydelivery.ValidateRegistryCACert(kittingCACert); err != nil {
		return platform.Options{}, nil, err
	}
	kittingAllowHTTP, err := parseOptionalBoolEnv("LIVEOPS_KITTING_REGISTRY_ALLOW_INSECURE_HTTP")
	if err != nil {
		return platform.Options{}, nil, err
	}
	disableCSB, err := parseOptionalBoolEnv("LIVEOPS_DISABLE_CSB")
	if err != nil {
		return platform.Options{}, nil, err
	}
	options := platform.Options{
		EnrollmentAgentBinary: os.Getenv("LIVEOPS_ENROLLMENT_AGENT_BINARY"),
		SoftwarePackageRoot:   os.Getenv("LIVEOPS_SOFTWARE_PACKAGE_ROOT"),
		StackStatusRules:      stackStatusRules,
		IACScriptRules:        scriptRules,
		SendAPIRules:          sendAPIRules,
		IACFileRules:          fileRules,
		Maintenance:           maintenance,
		Upgrade:               upgradeartifact.Source{Directory: os.Getenv("LIVEOPS_PLATFORM_UPGRADE_DIR"), TrustedDigest: os.Getenv("LIVEOPS_PLATFORM_UPGRADE_DIGEST")},
		Dialing:               gaiaprovider.Reports{CreateURL: os.Getenv("LIVEOPS_CONFIG_DIALING_REPORT_URL"), DetailURL: os.Getenv("LIVEOPS_CONFIG_DIALING_REPORT_DETAIL_URL")},
		IaCProvider:           infra, IaCProviders: infraByEnv,
		EngineeringHistory:              engineeringHistory,
		AppDeploy:                       appDeploy,
		TenantResourceProviders:         tenantProviders,
		CSBOrderReaders:                 csbReaders,
		RuntimeGlobalParameterProviders: runtimeGlobalProviders,
		MasterReportProviders:           masterReports,
		CSBStackProviders:               csbStacks,
		XACProviders:                    xacProviders,
		ECSProviders:                    ecsProviders,
		EKSProviders:                    eksProviders,
		ComponentProviders:              componentProviders,
		ECRProviders:                    ecrProviders,
		ELBCreateProviders:              elbProviders,
		ModelEC2Providers:               ec2Providers,
		ACLProviders:                    aclProviders,
		DNSBindProviders:                dnsBindProviders,
		GaussOpProviders:                gaussOpProviders,
		HistoricalDNSReaders:            dnsReaders,
		HistoricalGaussReaders:          gaussReaders,
		HeartbeatProviders:              heartbeatProviders,
		DirectBasement:                  directBasement,
		EnvironmentDSN:                  dsn,
		CMDB:                            legacycmdb.Options{DisableInstancePermissions: strings.EqualFold(os.Getenv("LIVEOPS_CMDB_INSTANCE_PERMISSIONS"), "false")},
		CMDBGaiaProviders:               gaiaHostsByEnv,
		Delivery: legacydelivery.Options{
			TemplateTargetDir:        os.Getenv("LIVEOPS_DELIVERY_TEMPLATE_TARGET_DIR"),
			TemplateTargetBucket:     os.Getenv("LIVEOPS_DELIVERY_TEMPLATE_TARGET_BUCKET"),
			CredentialKey:            os.Getenv("LIVEOPS_CREDENTIAL_KEY"),
			Storage: legacyobject.ObjectStore{
				Endpoint:         os.Getenv("LIVEOPS_OBS_ENDPOINT"),
				DefaultBucket:    os.Getenv("LIVEOPS_OBS_BUCKET"),
				AccessKey:        os.Getenv("LIVEOPS_OBS_ACCESS_KEY"),
				SecretKey:        os.Getenv("LIVEOPS_OBS_SECRET_KEY"),
				Region:           os.Getenv("LIVEOPS_OBS_REGION"),
				SignatureVersion: os.Getenv("LIVEOPS_OBS_SIGNATURE"),
			},
			Models:                           legacydelivery.ModelGateway{Endpoint: os.Getenv("LIVEOPS_MODEL_GATEWAY"), AppID: os.Getenv("LIVEOPS_MODEL_APP_ID"), UserID: os.Getenv("LIVEOPS_MODEL_USER_ID"), QueryKey: os.Getenv("LIVEOPS_MODEL_QUERY_KEY"), ImportKey: os.Getenv("LIVEOPS_MODEL_IMPORT_KEY")},
			VersionSourceDir:                 os.Getenv("LIVEOPS_DELIVERY_SFS_ROOT"),
			ParameterImportSourceID:          os.Getenv("LIVEOPS_DELIVERY_PARAMETER_SOURCE_ID"),
			VersionSourceBucket:              os.Getenv("LIVEOPS_DELIVERY_SOURCE_BUCKET"),
			KittingRegistryURL:               os.Getenv("LIVEOPS_KITTING_MODEL_REGISTRY"),
			KittingRegistryNamespace:         os.Getenv("LIVEOPS_KITTING_MODEL_NAMESPACE"),
			KittingRegistryAuth:              os.Getenv("LIVEOPS_KITTING_REGISTRIES"),
			KittingRegistryCACertPEM:         kittingCACert,
			KittingRegistryAllowInsecureHTTP: kittingAllowHTTP,
		},
		ConfigCenter:  legacyconfigcenter.Options{DefaultAppID: os.Getenv("LIVEOPS_CONFIG_APP_ID"), DefaultEnterprise: os.Getenv("LIVEOPS_CONFIG_ENTERPRISE"), WorkKey: workKey},
		SM4WorkKey:    sm4WorkKey,
		EncryptUseSM4: encryptUseSM4,
		AuditSigner:   auditSigner,
		DisableCSB:    disableCSB,
		LegacyProject: os.Getenv("LIVEOPS_INSTALLED_ENVIRONMENT"), LegacyAppID: os.Getenv("LIVEOPS_LEGACY_APP_ID"), Upstreams: os.Getenv("LIVEOPS_UPSTREAMS"),
		AdminPassword: os.Getenv("LIVEOPS_ADMIN_PASSWORD"), SeedSamples: os.Getenv("LIVEOPS_DEMO") == "1", SecureCookie: os.Getenv("LIVEOPS_SECURE_COOKIE") == "1",
	}
	if err := options.Delivery.Storage.ValidateOptional("LIVEOPS_OBS"); err != nil {
		return platform.Options{}, nil, err
	}
	if err := options.ConfigureConfigEnvironmentWorkKeys(os.Getenv("LIVEOPS_CONFIG_ENV_WORK_KEYS")); err != nil {
		return platform.Options{}, nil, err
	}
	if gaiaHosts.Available() {
		options.CMDB.HostIntelligence = gaiaHosts.Lookup
	}
	if err = options.Upgrade.Validate(); err != nil {
		return platform.Options{}, nil, err
	}
	options.Delivery.ImportPathKeyword = os.Getenv("LIVEOPS_IMPORT_PATH_KEYWORD")
	if days := os.Getenv("LIVEOPS_IMPORT_DAY_COUNT"); days != "" {
		n, e := strconv.Atoi(days)
		if e != nil || n < 0 {
			return platform.Options{}, nil, errors.New("LIVEOPS_IMPORT_DAY_COUNT 必须为非负整数")
		}
		options.Delivery.ImportDayCount = n
	}
	options.Software.AllowManualUpload = strings.EqualFold(os.Getenv("LIVEOPS_SOFTWARE_MANUAL_UPLOAD"), "true")
	options.Software.Registry = legacysoftware.MicroserviceRegistry{URL: os.Getenv("LIVEOPS_SERVICE_CATALOG_URL"), TokenURL: os.Getenv("LIVEOPS_SERVICE_CATALOG_TOKEN_URL"), Account: os.Getenv("LIVEOPS_SERVICE_CATALOG_ACCOUNT"), Secret: os.Getenv("LIVEOPS_SERVICE_CATALOG_SECRET"), Tenant: os.Getenv("LIVEOPS_SERVICE_CATALOG_TENANT"), Enterprise: os.Getenv("LIVEOPS_SERVICE_CATALOG_ENTERPRISE")}
	softwareOBS := legacyobject.ObjectStore{
		Endpoint:         os.Getenv("LIVEOPS_SOFTWARE_OBS_ENDPOINT"),
		DefaultBucket:    os.Getenv("LIVEOPS_SOFTWARE_OBS_BUCKET"),
		AccessKey:        os.Getenv("LIVEOPS_SOFTWARE_OBS_ACCESS_KEY"),
		SecretKey:        os.Getenv("LIVEOPS_SOFTWARE_OBS_SECRET_KEY"),
		Region:           os.Getenv("LIVEOPS_SOFTWARE_OBS_REGION"),
		SignatureVersion: os.Getenv("LIVEOPS_SOFTWARE_OBS_SIGNATURE"),
	}
	if err := softwareOBS.ValidateOptional("LIVEOPS_SOFTWARE_OBS"); err != nil {
		return platform.Options{}, nil, err
	}
	if softwareOBS.Endpoint != "" {
		repo := legacyobject.Repository{Store: softwareOBS, ManualUpload: strings.EqualFold(os.Getenv("LIVEOPS_SOFTWARE_MANUAL_UPLOAD"), "true")}
		if sources := os.Getenv("LIVEOPS_SOFTWARE_SOURCES"); sources != "" {
			repo.Sources = strings.Split(sources, ",")
		}
		options.Software.DeleteObject = repo.DeleteObject
	}
	var runtimeClient *legacyconfigcenter.RuntimeClient
	if endpoint := os.Getenv("LIVEOPS_CONFIG_GATEWAY"); endpoint != "" {
		settings := legacyconfigcenter.RuntimeSettings{Endpoint: endpoint, Method: os.Getenv("LIVEOPS_CONFIG_GATEWAY_METHOD"),
			AppID: options.ConfigCenter.DefaultAppID, Enterprise: options.ConfigCenter.DefaultEnterprise,
			Account: os.Getenv("LIVEOPS_CONFIG_IAM_ACCOUNT"), Password: os.Getenv("LIVEOPS_CONFIG_IAM_PASSWORD"), TokenKey: os.Getenv("LIVEOPS_CONFIG_TOKEN_KEY"),
			EnterprisesKey: os.Getenv("LIVEOPS_CONFIG_ENTERPRISES_KEY"), ProjectsKey: os.Getenv("LIVEOPS_CONFIG_PROJECTS_KEY"), BaseKey: os.Getenv("LIVEOPS_CONFIG_BASE_KEY"), PushKey: os.Getenv("LIVEOPS_CONFIG_PUSH_KEY"),
		}
		runtimeClient, err = legacyconfigcenter.NewRuntimeClient(db, settings)
		if err != nil {
			return platform.Options{}, nil, err
		}
		options.ConfigCenter.External = runtimeClient
	}
	return options, runtimeClient, nil
}

func parseOptionalBoolEnv(name string) (bool, error) {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv(name)))
	switch raw {
	case "", "false", "0":
		return false, nil
	case "true", "1":
		return true, nil
	default:
		return false, errors.New(name + " 仅支持 true 或 false")
	}
}

func loadOptionalInlineOrFilePEM(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	if strings.HasPrefix(raw, "@") {
		p := strings.TrimSpace(strings.TrimPrefix(raw, "@"))
		if p == "" {
			return "", errors.New("证书文件路径不能为空")
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return "", errors.New("无法读取配置的镜像仓库 CA 证书文件")
		}
		return strings.TrimSpace(string(data)), nil
	}
	return raw, nil
}
