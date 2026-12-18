// Package sampleproduct generates deterministic two-version (1.0.0, 1.1.0) sample product
// fixtures and real multi-agent test harnesses for P5 delivery scenario acceptance (P5-14).
package sampleproduct

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	ProductCode = "sample-erp"
	ProductName = "样例业务平台"
)

// BuildOptions controls generated sample product fixtures.
type BuildOptions struct {
	LargeArtifactBytes int64              // Size of report-worker large binary (default 1 MiB; set 1<<30 for 1 GiB E2E)
	SigningKey         ed25519.PrivateKey // Optional Ed25519 private key to sign manifest v2
	IncludeContainer   bool               // Include container service gateway-k8s (for P5-19)
}

// ParamDefinition describes a typed parameter required by a product version (Manifest v2).
type ParamDefinition struct {
	Key          string `json:"key"`
	Scope        string `json:"scope"` // "environment" or "service"
	Service      string `json:"service,omitempty"`
	Type         string `json:"type"` // "string", "int", "bool", "host_list", "secret", "jdbc"
	Required     bool   `json:"required"`
	DefaultValue string `json:"defaultValue,omitempty"`
	Sensitive    bool   `json:"sensitive,omitempty"`
	Description  string `json:"description"`
}

// CheckSpec describes a service check shipped with the product version.
type CheckSpec struct {
	Name            string `json:"name"`
	Kind            string `json:"kind"`      // "http", "tcp", "process", "script"
	Execution       string `json:"execution"` // "platform" or "node"
	Target          string `json:"target"`
	ExpectedCode    int    `json:"expectedCode,omitempty"`
	ExpectedContent string `json:"expectedContent,omitempty"`
	TimeoutSeconds  int    `json:"timeoutSeconds"`
	Retries         int    `json:"retries"`
	IntervalSeconds int    `json:"intervalSeconds"`
	StartupWaitSec  int    `json:"startupWaitSeconds,omitempty"`
}

// FailurePolicySpec configures default step/host failure handling for a service.
type FailurePolicySpec struct {
	RetryCount              int    `json:"retryCount,omitempty"`
	RetryIntervalSeconds    int    `json:"retryIntervalSeconds,omitempty"`
	OnFailure               string `json:"onFailure,omitempty"` // "fail" or "continue"
	BatchSize               int    `json:"batchSize,omitempty"`
	MaxConcurrency          int    `json:"maxConcurrency,omitempty"`
	FailureTolerancePercent int    `json:"failureTolerancePercent,omitempty"`
	CancelOthersOnFailure   *bool  `json:"cancelOthersOnFailure,omitempty"`
}

// ScriptEntry describes a script shipped in the product version along with its SHA-256 digest.
type ScriptEntry struct {
	Name    string   `json:"name"`
	Service string   `json:"service"`
	Type    string   `json:"type"` // "shell" or "sql"
	Path    string   `json:"path"`
	Content string   `json:"-"`
	SHA256  string   `json:"sha256"`
	Params  []string `json:"params,omitempty"`
}

// ArtifactEntry describes an artifact inside both Manifest v1 (artifactory[]) and Manifest v2.
type ArtifactEntry struct {
	ID             string `json:"id"`
	Type           string `json:"type"`
	Name           string `json:"name"`
	ServiceName    string `json:"service_name"`
	Version        string `json:"version"`
	Path           string `json:"path"`
	Pathname       string `json:"pathname,omitempty"`
	TagInfo        string `json:"tag_info,omitempty"`
	ChecksumSHA256 string `json:"checksum_sha256"`
	Size           int64  `json:"size"`
}

// ServiceSpec describes one service in the product version (Manifest v2).
type ServiceSpec struct {
	Name                 string            `json:"name"`
	App                  string            `json:"app"`
	Tier                 string            `json:"tier"` // M1, M2, M3
	DependsOn            []string          `json:"dependsOn,omitempty"`
	DeployMode           string            `json:"deployMode"` // "template", "release", "container"
	TemplateRef          string            `json:"templateRef"`
	ArtifactRefs         []string          `json:"artifactRefs"`
	DefaultReplicas      int               `json:"defaultReplicas"`
	DefaultSpec          map[string]string `json:"defaultSpec,omitempty"`
	DeployTimeoutSeconds int               `json:"deployTimeoutSeconds"`
	FailurePolicy        FailurePolicySpec `json:"failurePolicy,omitempty"`
	Checks               []CheckSpec       `json:"checks,omitempty"`
	SQLFile              string            `json:"sqlFile,omitempty"`
	SQLVersion           string            `json:"sqlVersion,omitempty"`
	ContainerManifest    string            `json:"containerManifest,omitempty"`
}

// ManifestV2 is the version-2 product delivery manifest defined by 方案 5.8 & 6.14 (P5-16).
type ManifestV2 struct {
	FormatVersion int               `json:"formatVersion"`
	Product       string            `json:"product"`
	Name          string            `json:"name"`
	Version       string            `json:"version"`
	Description   string            `json:"description"`
	UpgradeFrom   []string          `json:"upgradeFrom,omitempty"`
	Artifactory   []ArtifactEntry   `json:"artifactory"`
	Services      []ServiceSpec     `json:"services"`
	Parameters    []ParamDefinition `json:"parameters"`
	Scripts       []ScriptEntry     `json:"scripts"`
	Signature     string            `json:"signature,omitempty"`
	SignatureAlg  string            `json:"signatureAlgorithm,omitempty"`
}

// ManifestV1 is the legacy-compatible package.json manifest (方案 5.8 v1).
type ManifestV1 struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Version     string          `json:"version"`
	Description string          `json:"description"`
	KittingType string          `json:"kitting_type"`
	Artifactory []ArtifactEntry `json:"artifactory"`
}

// BuiltVersion holds the generated fixture directory and parsed manifests for one version.
type BuiltVersion struct {
	Version        string
	RootDir        string // Kit root dir passed to HIOPS_DELIVERY_KIT_ROOT
	ProductDir     string // <RootDir>/<Version>/<ProductCode>
	ManifestV1Path string
	ManifestV2Path string
	ManifestV1     ManifestV1
	ManifestV2     ManifestV2
	Templates      map[string]map[string]any // templateRef -> native template document
	Scripts        map[string]ScriptEntry
	PublicKey      ed25519.PublicKey
}

// GenerateSigningKeyPair generates an Ed25519 key pair for optional manifest signing tests.
func GenerateSigningKeyPair() (ed25519.PublicKey, ed25519.PrivateKey, error) {
	return ed25519.GenerateKey(rand.Reader)
}

// CanonicalManifestV2Bytes returns deterministic JSON bytes of m with Signature fields cleared.
func CanonicalManifestV2Bytes(m ManifestV2) ([]byte, error) {
	m.Signature = ""
	m.SignatureAlg = ""
	return json.Marshal(m)
}

// VerifyManifestV2Signature verifies the optional Ed25519 signature on m.
func VerifyManifestV2Signature(m ManifestV2, pub ed25519.PublicKey) bool {
	if m.Signature == "" || len(pub) != ed25519.PublicKeySize {
		return false
	}
	sig, err := base64.StdEncoding.DecodeString(m.Signature)
	if err != nil {
		return false
	}
	payload, err := CanonicalManifestV2Bytes(m)
	if err != nil {
		return false
	}
	return ed25519.Verify(pub, payload, sig)
}

// BuildVersion writes a complete on-disk sample product kit for version "1.0.0" or "1.1.0".
// Large artifacts are streamed directly to disk while computing SHA-256 so memory stays O(1).
func BuildVersion(rootDir, version string, opts BuildOptions) (*BuiltVersion, error) {
	if version != "1.0.0" && version != "1.1.0" {
		return nil, fmt.Errorf("不支持样例产品版本 %q（支持 1.0.0 和 1.1.0）", version)
	}
	if opts.LargeArtifactBytes <= 0 {
		opts.LargeArtifactBytes = 1 << 20 // 1 MiB default for fast tests
	}

	prodDir := filepath.Join(rootDir, version, ProductCode)
	if err := os.MkdirAll(prodDir, 0o700); err != nil {
		return nil, err
	}

	writeText := func(relPath, content string) (string, int64, error) {
		full := filepath.Join(prodDir, filepath.FromSlash(strings.TrimPrefix(relPath, "/")))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			return "", 0, err
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			return "", 0, err
		}
		sum := sha256.Sum256([]byte(content))
		return hex.EncodeToString(sum[:]), int64(len(content)), nil
	}

	writeStreamingBinary := func(relPath string, size int64, seed byte) (string, int64, error) {
		full := filepath.Join(prodDir, filepath.FromSlash(strings.TrimPrefix(relPath, "/")))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			return "", 0, err
		}
		f, err := os.OpenFile(full, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return "", 0, err
		}
		defer f.Close()
		h := sha256.New()
		w := io.MultiWriter(f, h)
		chunk := make([]byte, 256<<10) // 256 KiB reusable buffer -> O(1) RAM
		for i := range chunk {
			chunk[i] = byte((i + int(seed)) % 251)
		}
		// Embed deterministic executable header (fixed artifact version 1.0.0 so unchanged across 1.1.0).
		header := []byte("#!/bin/sh\n# sample-erp report-worker 1.0.0\necho report-worker-1.0.0\nexit 0\n")
		var remaining = size
		if int64(len(header)) < remaining {
			if _, err := w.Write(header); err != nil {
				return "", 0, err
			}
			remaining -= int64(len(header))
		}
		for remaining > 0 {
			n := int64(len(chunk))
			if remaining < n {
				n = remaining
			}
			if _, err := w.Write(chunk[:n]); err != nil {
				return "", 0, err
			}
			remaining -= n
		}
		if err := f.Close(); err != nil {
			return "", 0, err
		}
		return hex.EncodeToString(h.Sum(nil)), size, nil
	}

	// Version-specific differences per P5-14:
	// 1.1.0 changes exactly 2 services (auth-svc, order-api), 1 script (order-api-deploy.sh), and adds 1 param (ORDER_RATE_LIMIT).
	authVer := "1.0.0"
	orderVer := "1.0.0"
	orderScriptBody := "#!/bin/sh\nset -eu\necho \"order-api-ready v1.0.0\"\n"
	if version == "1.1.0" {
		authVer = "1.1.0"
		orderVer = "1.1.0"
		orderScriptBody = "#!/bin/sh\nset -eu\necho \"order-api-ready v1.1.0 rate_limit=${ORDER_RATE_LIMIT}\"\n"
	}

	dbSQLContent := "CREATE TABLE IF NOT EXISTS sample_erp_orders (id text PRIMARY KEY, version text NOT NULL, created_at timestamptz NOT NULL DEFAULT now());\nINSERT INTO sample_erp_orders(id, version) VALUES ('seed-1.0.0', '1.0.0') ON CONFLICT (id) DO NOTHING;\n"
	cfgScriptBody := "#!/bin/sh\nset -eu\necho \"cfg-core-ready v1.0.0\"\n"
	authScriptBody := "#!/bin/sh\nset -eu\necho \"auth-svc-ready\"\n"
	reportScriptBody := "#!/bin/sh\nset -eu\ntest -s \"${HIOPS_ARTIFACT_DIR}/report-worker.bin\"\necho \"report-worker-ready v1.0.0 artifact=${HIOPS_ARTIFACT_DIR}/report-worker.bin\"\n"

	artifacts := make([]ArtifactEntry, 0, 12)
	addTextArtifact := func(id, typ, name, svc, ver, relPath, tag, content string) error {
		sum, sz, err := writeText(relPath, content)
		if err != nil {
			return err
		}
		artifacts = append(artifacts, ArtifactEntry{
			ID:             id,
			Type:           typ,
			Name:           name,
			ServiceName:    svc,
			Version:        ver,
			Path:           relPath,
			TagInfo:        tag,
			ChecksumSHA256: sum,
			Size:           sz,
		})
		return nil
	}

	// 1. SQL file for db-init (M1)
	if err := addTextArtifact("art-db-sql", "file", "001_init.sql", "db-init", "1.0.0", "/db-init/1.0.0/001_init.sql", "Deploy Package&NZ", dbSQLContent); err != nil {
		return nil, err
	}
	// 2. Packages for cfg-core (unchanged in 1.1.0), auth-svc (changed in 1.1.0), order-api (changed in 1.1.0)
	if err := addTextArtifact("art-cfg-core", "package", "cfg-core-1.0.0.conf", "cfg-core", "1.0.0", "/cfg-core/1.0.0/cfg-core.conf", "Deploy Package&NZ", "CFG_CORE_VERSION=1.0.0\n"); err != nil {
		return nil, err
	}
	if err := addTextArtifact("art-auth-svc", "package", "auth-svc-"+authVer+".conf", "auth-svc", authVer, "/auth-svc/"+authVer+"/auth-svc.conf", "Deploy Package&NZ", "AUTH_SVC_VERSION="+authVer+"\n"); err != nil {
		return nil, err
	}
	if err := addTextArtifact("art-order-api", "package", "order-api-"+orderVer+".conf", "order-api", orderVer, "/order-api/"+orderVer+"/order-api.conf", "Deploy Package&NZ", "ORDER_API_VERSION="+orderVer+"\n"); err != nil {
		return nil, err
	}

	// 3. Large artifact for report-worker (M3, unchanged in 1.1.0) streamed O(1) RAM
	largeRel := "/report-worker/1.0.0/report-worker.bin"
	largeSHA, largeSize, err := writeStreamingBinary(largeRel, opts.LargeArtifactBytes, 17)
	if err != nil {
		return nil, err
	}
	artifacts = append(artifacts, ArtifactEntry{
		ID:             "art-report-worker",
		Type:           "package",
		Name:           "report-worker.bin",
		ServiceName:    "report-worker",
		Version:        "1.0.0",
		Path:           largeRel,
		TagInfo:        "Deploy Package&NZ",
		ChecksumSHA256: largeSHA,
		Size:           largeSize,
	})

	// 4. Scripts with SHA-256 digests
	scriptDefs := []ScriptEntry{
		{Name: "cfg-core-deploy", Service: "cfg-core", Type: "shell", Path: "/scripts/cfg-core-deploy.sh", Content: cfgScriptBody},
		{Name: "auth-svc-deploy", Service: "auth-svc", Type: "shell", Path: "/scripts/auth-svc-deploy.sh", Content: authScriptBody},
		{Name: "order-api-deploy", Service: "order-api", Type: "shell", Path: "/scripts/order-api-deploy.sh", Content: orderScriptBody},
		{Name: "report-worker-deploy", Service: "report-worker", Type: "shell", Path: "/scripts/report-worker-deploy.sh", Content: reportScriptBody},
	}
	scriptsMap := make(map[string]ScriptEntry, len(scriptDefs))
	for i := range scriptDefs {
		sum, _, err := writeText(scriptDefs[i].Path, scriptDefs[i].Content)
		if err != nil {
			return nil, err
		}
		scriptDefs[i].SHA256 = sum
		scriptsMap[scriptDefs[i].Name] = scriptDefs[i]
	}

	// 5. Native template definitions
	templates := map[string]map[string]any{
		"tpl-db-init": {
			"amName":    "sample-db-init",
			"amVersion": "1.0.0",
			"steps": []map[string]any{
				{
					"stepName":      "执行数据库初始化脚本",
					"stepType":      "sqlTool",
					"connectionUrl": "${DB_JDBC_URL}",
					"username":      "${DB_USERNAME}",
					"password":      "${DB_PASSWORD}",
					"sqlFile":       "/db-init/1.0.0/001_init.sql",
					"sqlVersion":    "1.0.0",
				},
			},
		},
		"tpl-cfg-core": {
			"amName":    "sample-cfg-core",
			"amVersion": "1.0.0",
			"steps": []map[string]any{
				{"stepName": "执行核心配置脚本", "stepType": "script", "scriptName": "cfg-core-deploy", "script": cfgScriptBody},
			},
		},
		"tpl-auth-svc": {
			"amName":    "sample-auth-svc",
			"amVersion": authVer,
			"steps": []map[string]any{
				{"stepName": "执行认证服务脚本", "stepType": "script", "scriptName": "auth-svc-deploy", "script": authScriptBody},
			},
		},
		"tpl-order-api": {
			"amName":    "sample-order-api",
			"amVersion": orderVer,
			"steps": []map[string]any{
				{"stepName": "执行订单接口脚本", "stepType": "script", "scriptName": "order-api-deploy", "script": orderScriptBody},
			},
		},
		"tpl-report-worker": {
			"amName":    "sample-report-worker",
			"amVersion": "1.0.0",
			"steps": []map[string]any{
				{"stepName": "执行报表作业脚本", "stepType": "script", "scriptName": "report-worker-deploy", "script": reportScriptBody},
			},
		},
	}
	for tplRef, doc := range templates {
		raw, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			return nil, err
		}
		if err := addTextArtifact("art-"+tplRef, "file", tplRef+".json", strings.TrimPrefix(tplRef, "tpl-"), version, "/templates/"+tplRef+".json", "Deploy Template&NZ", string(raw)); err != nil {
			return nil, err
		}
	}

	// 6. Parameters (1.1.0 adds ORDER_RATE_LIMIT)
	params := []ParamDefinition{
		{Key: "DB_JDBC_URL", Scope: "environment", Type: "jdbc", Required: true, Description: "PostgreSQL 目标库连接串"},
		{Key: "DB_USERNAME", Scope: "environment", Type: "string", Required: true, DefaultValue: "hiops", Description: "数据库账号"},
		{Key: "DB_PASSWORD", Scope: "environment", Type: "secret", Required: true, Sensitive: true, Description: "数据库密码"},
		{Key: "SERVICE_PORT_BASE", Scope: "environment", Type: "int", Required: false, DefaultValue: "18080", Description: "基础服务端口"},
	}
	if version == "1.1.0" {
		params = append(params, ParamDefinition{
			Key:          "ORDER_RATE_LIMIT",
			Scope:        "service",
			Service:      "order-api",
			Type:         "int",
			Required:     true,
			DefaultValue: "200",
			Description:  "订单接口每分钟限流阈值（1.1.0 新增必填参数）",
		})
	}

	// 7. Five services across M1/M2/M3 with explicit DAG dependsOn + checks + timeouts + failure policy
	cancelTrue := true
	services := []ServiceSpec{
		{
			Name:                 "db-init",
			App:                  ProductCode,
			Tier:                 "M1",
			DeployMode:           "template",
			TemplateRef:          "tpl-db-init",
			ArtifactRefs:         []string{"art-db-sql", "art-tpl-db-init"},
			DefaultReplicas:      1,
			DefaultSpec:          map[string]string{"cpu": "1", "memory": "512Mi"},
			DeployTimeoutSeconds: 600,
			SQLFile:              "/db-init/1.0.0/001_init.sql",
			SQLVersion:           "1.0.0",
			FailurePolicy:        FailurePolicySpec{RetryCount: 1, RetryIntervalSeconds: 2, OnFailure: "fail"},
		},
		{
			Name:                 "cfg-core",
			App:                  ProductCode,
			Tier:                 "M1",
			DeployMode:           "template",
			TemplateRef:          "tpl-cfg-core",
			ArtifactRefs:         []string{"art-cfg-core", "art-tpl-cfg-core"},
			DefaultReplicas:      1,
			DefaultSpec:          map[string]string{"cpu": "1", "memory": "1Gi"},
			DeployTimeoutSeconds: 600,
			FailurePolicy:        FailurePolicySpec{RetryCount: 1, RetryIntervalSeconds: 2, OnFailure: "fail"},
			Checks: []CheckSpec{
				{Name: "cfg-core-script-check", Kind: "script", Execution: "node", Target: "cfg-core-deploy", TimeoutSeconds: 15, Retries: 2, IntervalSeconds: 1},
			},
		},
		{
			Name:                 "auth-svc",
			App:                  ProductCode,
			Tier:                 "M2",
			DependsOn:            []string{"db-init", "cfg-core"},
			DeployMode:           "template",
			TemplateRef:          "tpl-auth-svc",
			ArtifactRefs:         []string{"art-auth-svc", "art-tpl-auth-svc"},
			DefaultReplicas:      1,
			DefaultSpec:          map[string]string{"cpu": "2", "memory": "2Gi"},
			DeployTimeoutSeconds: 900,
			FailurePolicy:        FailurePolicySpec{RetryCount: 1, RetryIntervalSeconds: 2, OnFailure: "fail"},
			Checks: []CheckSpec{
				{Name: "auth-svc-script-check", Kind: "script", Execution: "node", Target: "auth-svc-deploy", TimeoutSeconds: 15, Retries: 2, IntervalSeconds: 1},
			},
		},
		{
			Name:                 "order-api",
			App:                  ProductCode,
			Tier:                 "M3",
			DependsOn:            []string{"auth-svc"},
			DeployMode:           "template",
			TemplateRef:          "tpl-order-api",
			ArtifactRefs:         []string{"art-order-api", "art-tpl-order-api"},
			DefaultReplicas:      2,
			DefaultSpec:          map[string]string{"cpu": "2", "memory": "4Gi"},
			DeployTimeoutSeconds: 900,
			FailurePolicy:        FailurePolicySpec{RetryCount: 2, RetryIntervalSeconds: 2, OnFailure: "fail", BatchSize: 1, MaxConcurrency: 2, FailureTolerancePercent: 0, CancelOthersOnFailure: &cancelTrue},
			Checks: []CheckSpec{
				{Name: "order-api-script-check", Kind: "script", Execution: "node", Target: "order-api-deploy", TimeoutSeconds: 15, Retries: 2, IntervalSeconds: 1},
			},
		},
		{
			Name:                 "report-worker",
			App:                  ProductCode,
			Tier:                 "M3",
			DependsOn:            []string{"auth-svc"},
			DeployMode:           "release",
			TemplateRef:          "tpl-report-worker",
			ArtifactRefs:         []string{"art-report-worker", "art-tpl-report-worker"},
			DefaultReplicas:      1,
			DefaultSpec:          map[string]string{"cpu": "2", "memory": "4Gi"},
			DeployTimeoutSeconds: 1800,
			FailurePolicy:        FailurePolicySpec{RetryCount: 1, RetryIntervalSeconds: 2, OnFailure: "fail"},
		},
	}

	if opts.IncludeContainer {
		k8sManifest := fmt.Sprintf(`apiVersion: apps/v1
kind: Deployment
metadata:
  name: gateway-k8s
  namespace: sample-erp
spec:
  replicas: 2
  selector:
    matchLabels:
      app: gateway-k8s
  template:
    metadata:
      labels:
        app: gateway-k8s
    spec:
      containers:
        - name: gateway
          image: sample-erp/gateway-k8s:%s
          resources:
            requests:
              cpu: "500m"
              memory: "512Mi"
            limits:
              cpu: "1000m"
              memory: "1Gi"
`, version)
		if err := addTextArtifact("art-gateway-k8s-yaml", "file", "gateway-k8s.yaml", "gateway-k8s", version, "/gateway-k8s/"+version+"/gateway-k8s.yaml", "Deploy Template&NZ", k8sManifest); err != nil {
			return nil, err
		}
		services = append(services, ServiceSpec{
			Name:                 "gateway-k8s",
			App:                  ProductCode,
			Tier:                 "M3",
			DependsOn:            []string{"order-api"},
			DeployMode:           "container",
			TemplateRef:          "k8s:gateway-k8s",
			ArtifactRefs:         []string{"art-gateway-k8s-yaml"},
			DefaultReplicas:      2,
			DefaultSpec:          map[string]string{"cpu": "500m", "cpuLimit": "1000m", "memory": "512Mi", "memoryLimit": "1Gi"},
			DeployTimeoutSeconds: 600,
			ContainerManifest:    "/gateway-k8s/" + version + "/gateway-k8s.yaml",
		})
	}

	var upgradeFrom []string
	if version == "1.1.0" {
		upgradeFrom = []string{"1.0.0"}
	}

	v1 := ManifestV1{
		ID:          "kit-" + ProductCode + "-" + version,
		Name:        ProductCode,
		Version:     version,
		Description: ProductName + " " + version + " 交付齐套（v1 兼容清单）",
		KittingType: "standard",
		Artifactory: artifacts,
	}
	v2 := ManifestV2{
		FormatVersion: 2,
		Product:       ProductCode,
		Name:          ProductName,
		Version:       version,
		Description:   ProductName + " " + version + " 产品版本清单（v2）",
		UpgradeFrom:   upgradeFrom,
		Artifactory:   artifacts,
		Services:      services,
		Parameters:    params,
		Scripts:       scriptDefs,
	}

	var pubKey ed25519.PublicKey
	if len(opts.SigningKey) == ed25519.PrivateKeySize {
		canonical, err := CanonicalManifestV2Bytes(v2)
		if err != nil {
			return nil, err
		}
		sig := ed25519.Sign(opts.SigningKey, canonical)
		v2.Signature = base64.StdEncoding.EncodeToString(sig)
		v2.SignatureAlg = "Ed25519"
		pubKey = opts.SigningKey.Public().(ed25519.PublicKey)
	}

	v1Bytes, err := json.MarshalIndent(v1, "", "  ")
	if err != nil {
		return nil, err
	}
	v2Bytes, err := json.MarshalIndent(v2, "", "  ")
	if err != nil {
		return nil, err
	}

	v1Path := filepath.Join(prodDir, "package.json")
	v2Path := filepath.Join(prodDir, "manifest-v2.json")
	if err := os.WriteFile(v1Path, v1Bytes, 0o600); err != nil {
		return nil, err
	}
	if err := os.WriteFile(v2Path, v2Bytes, 0o600); err != nil {
		return nil, err
	}

	return &BuiltVersion{
		Version:        version,
		RootDir:        rootDir,
		ProductDir:     prodDir,
		ManifestV1Path: v1Path,
		ManifestV2Path: v2Path,
		ManifestV1:     v1,
		ManifestV2:     v2,
		Templates:      templates,
		Scripts:        scriptsMap,
		PublicKey:      pubKey,
	}, nil
}

// DiffServiceChanges compares two ManifestV2 versions and returns sorted names of services
// whose artifacts, template ref, scripts, SQL, or container manifest changed.
func DiffServiceChanges(from, to ManifestV2) []string {
	artDigest := func(m ManifestV2) map[string]string {
		out := make(map[string]string, len(m.Artifactory))
		for _, a := range m.Artifactory {
			out[a.ID] = a.ChecksumSHA256
		}
		return out
	}
	scriptDigest := func(m ManifestV2) map[string]string {
		out := make(map[string]string, len(m.Scripts))
		for _, s := range m.Scripts {
			out[s.Service+":"+s.Name] = s.SHA256
		}
		return out
	}
	fromArts, toArts := artDigest(from), artDigest(to)
	fromScripts, toScripts := scriptDigest(from), scriptDigest(to)
	fromSvc := make(map[string]ServiceSpec, len(from.Services))
	for _, s := range from.Services {
		fromSvc[s.Name] = s
	}

	var changed []string
	for _, cur := range to.Services {
		prev, ok := fromSvc[cur.Name]
		if !ok {
			changed = append(changed, cur.Name)
			continue
		}
		if prev.TemplateRef != cur.TemplateRef || prev.DeployMode != cur.DeployMode ||
			prev.SQLVersion != cur.SQLVersion || prev.ContainerManifest != cur.ContainerManifest ||
			len(prev.ArtifactRefs) != len(cur.ArtifactRefs) {
			changed = append(changed, cur.Name)
			continue
		}
		diffFound := false
		for i, ref := range cur.ArtifactRefs {
			if prev.ArtifactRefs[i] != ref || fromArts[ref] != toArts[ref] {
				diffFound = true
				break
			}
		}
		if !diffFound {
			for k, d := range toScripts {
				if strings.HasPrefix(k, cur.Name+":") && fromScripts[k] != d {
					diffFound = true
					break
				}
			}
		}
		if diffFound {
			changed = append(changed, cur.Name)
		}
	}
	return changed
}
