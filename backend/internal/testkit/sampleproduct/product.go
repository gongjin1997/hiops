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
	"hiops/internal/delivery/version"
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

// BuiltVersion holds the generated fixture directory and parsed manifests for one version.
type BuiltVersion struct {
	Version        string
	RootDir        string // Kit root dir passed to HIOPS_DELIVERY_KIT_ROOT
	ProductDir     string // <RootDir>/<Version>/<ProductCode>
	ManifestV2Path string
	ManifestV2     version.ManifestV2
	Templates      map[string]map[string]any // templateRef -> native template document
	Scripts        map[string]version.ScriptEntry
	PublicKey      ed25519.PublicKey
}

// GenerateSigningKeyPair generates an Ed25519 key pair for optional manifest signing tests.
func GenerateSigningKeyPair() (ed25519.PublicKey, ed25519.PrivateKey, error) {
	return ed25519.GenerateKey(rand.Reader)
}

// BuildVersion writes a complete on-disk sample product kit for version "1.0.0" or "1.1.0".
// Large artifacts are streamed directly to disk while computing SHA-256 so memory stays O(1).
func BuildVersion(rootDir, release string, opts BuildOptions) (*BuiltVersion, error) {
	if release != "1.0.0" && release != "1.1.0" {
		return nil, fmt.Errorf("不支持样例产品版本 %q（支持 1.0.0 和 1.1.0）", release)
	}
	if opts.LargeArtifactBytes <= 0 {
		opts.LargeArtifactBytes = 1 << 20 // 1 MiB default for fast tests
	}

	prodDir := filepath.Join(rootDir, release, ProductCode)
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
	if release == "1.1.0" {
		authVer = "1.1.0"
		orderVer = "1.1.0"
		orderScriptBody = "#!/bin/sh\nset -eu\necho \"order-api-ready v1.1.0 rate_limit=${ORDER_RATE_LIMIT}\"\n"
	}

	dbSQLContent := "CREATE TABLE IF NOT EXISTS sample_erp_orders (id text PRIMARY KEY, version text NOT NULL, created_at timestamptz NOT NULL DEFAULT now());\nINSERT INTO sample_erp_orders(id, version) VALUES ('seed-1.0.0', '1.0.0') ON CONFLICT (id) DO NOTHING;\n"
	cfgScriptBody := "#!/bin/sh\nset -eu\necho \"cfg-core-ready v1.0.0\"\n"
	authScriptBody := "#!/bin/sh\nset -eu\necho \"auth-svc-ready\"\n"
	reportScriptBody := "#!/bin/sh\nset -eu\ntest -s \"${HIOPS_ARTIFACT_DIR}/report-worker.bin\"\necho \"report-worker-ready v1.0.0 artifact=${HIOPS_ARTIFACT_DIR}/report-worker.bin\"\n"

	artifacts := make([]version.ArtifactEntry, 0, 12)
	addTextArtifact := func(id, typ, name, svc, ver, relPath, tag, content string) error {
		sum, sz, err := writeText(relPath, content)
		if err != nil {
			return err
		}
		artifacts = append(artifacts, version.ArtifactEntry{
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
	artifacts = append(artifacts, version.ArtifactEntry{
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
	scriptDefs := []version.ScriptEntry{
		{Name: "cfg-core-deploy", Service: "cfg-core", Type: "shell", Path: "/scripts/cfg-core-deploy.sh", Content: cfgScriptBody},
		{Name: "auth-svc-deploy", Service: "auth-svc", Type: "shell", Path: "/scripts/auth-svc-deploy.sh", Content: authScriptBody},
		{Name: "order-api-deploy", Service: "order-api", Type: "shell", Path: "/scripts/order-api-deploy.sh", Content: orderScriptBody},
		{Name: "report-worker-deploy", Service: "report-worker", Type: "shell", Path: "/scripts/report-worker-deploy.sh", Content: reportScriptBody},
	}
	scriptsMap := make(map[string]version.ScriptEntry, len(scriptDefs))
	for i := range scriptDefs {
		sum, _, err := writeText(scriptDefs[i].Path, scriptDefs[i].Content)
		if err != nil {
			return nil, err
		}
		scriptDefs[i].SHA256 = sum
		scriptsMap[scriptDefs[i].Name] = scriptDefs[i]
	}

	// 5. Native template definitions
	scriptTemplate := func(name, ver, step, script string) map[string]any {
		return map[string]any{"name": name, "version": ver, "steps": []map[string]any{
			{"key": "deploy", "name": step, "type": "script", "config": map[string]any{"scriptName": script, "scriptContent": scriptsMap[script].Content}},
		}}
	}
	templates := map[string]map[string]any{
		"tpl-db-init": {"name": "sample-db-init", "version": "1.0.0", "steps": []map[string]any{
			{"key": "init", "name": "执行数据库初始化脚本", "type": "sqlTool", "config": map[string]any{"sqlFile": "/db-init/1.0.0/001_init.sql", "sqlVersion": "1.0.0"}},
		}},
		"tpl-cfg-core":      scriptTemplate("sample-cfg-core", "1.0.0", "执行核心配置脚本", "cfg-core-deploy"),
		"tpl-auth-svc":      scriptTemplate("sample-auth-svc", authVer, "执行认证服务脚本", "auth-svc-deploy"),
		"tpl-order-api":     scriptTemplate("sample-order-api", orderVer, "执行订单接口脚本", "order-api-deploy"),
		"tpl-report-worker": scriptTemplate("sample-report-worker", "1.0.0", "执行报表作业脚本", "report-worker-deploy"),
	}
	for tplRef, doc := range templates {
		raw, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			return nil, err
		}
		if err := addTextArtifact("art-"+tplRef, "file", tplRef+".json", strings.TrimPrefix(tplRef, "tpl-"), release, "/templates/"+tplRef+".json", "Deploy Template&NZ", string(raw)); err != nil {
			return nil, err
		}
	}

	// 6. Parameters (1.1.0 adds ORDER_RATE_LIMIT)
	params := []version.ParamDefinition{
		{Key: "DB_JDBC_URL", Scope: "environment", Type: "jdbc", Required: true, Description: "PostgreSQL 目标库连接串"},
		{Key: "DB_USERNAME", Scope: "environment", Type: "string", Required: true, DefaultValue: "hiops", Description: "数据库账号"},
		{Key: "DB_PASSWORD", Scope: "environment", Type: "secret", Required: true, Sensitive: true, Description: "数据库密码"},
		{Key: "SERVICE_PORT_BASE", Scope: "environment", Type: "int", Required: false, DefaultValue: "18080", Description: "基础服务端口"},
	}
	if release == "1.1.0" {
		params = append(params, version.ParamDefinition{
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
	services := []version.ServiceSpec{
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
			Connection:           "sample",
			SQLFile:              "/db-init/1.0.0/001_init.sql",
			SQLVersion:           "1.0.0",
			FailurePolicy:        version.FailurePolicySpec{RetryCount: 1, RetryIntervalSeconds: 2, OnFailure: "fail"},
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
			FailurePolicy:        version.FailurePolicySpec{RetryCount: 1, RetryIntervalSeconds: 2, OnFailure: "fail"},
			Checks: []version.CheckSpec{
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
			FailurePolicy:        version.FailurePolicySpec{RetryCount: 1, RetryIntervalSeconds: 2, OnFailure: "fail"},
			Checks: []version.CheckSpec{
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
			FailurePolicy:        version.FailurePolicySpec{RetryCount: 2, RetryIntervalSeconds: 2, OnFailure: "fail", BatchSize: 1, MaxConcurrency: 2, FailureTolerancePercent: 0, CancelOthersOnFailure: &cancelTrue},
			Checks: []version.CheckSpec{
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
			FailurePolicy:        version.FailurePolicySpec{RetryCount: 1, RetryIntervalSeconds: 2, OnFailure: "fail"},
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
`, release)
		if err := addTextArtifact("art-gateway-k8s-yaml", "file", "gateway-k8s.yaml", "gateway-k8s", release, "/gateway-k8s/"+release+"/gateway-k8s.yaml", "Deploy Template&NZ", k8sManifest); err != nil {
			return nil, err
		}
		services = append(services, version.ServiceSpec{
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
			ContainerManifest:    "/gateway-k8s/" + release + "/gateway-k8s.yaml",
		})
	}

	var upgradeFrom []string
	if release == "1.1.0" {
		upgradeFrom = []string{"1.0.0"}
	}

	v2 := version.ManifestV2{
		FormatVersion: 2,
		Product:       ProductCode,
		Name:          ProductName,
		Version:       release,
		Description:   ProductName + " " + release + " 产品版本清单（v2）",
		UpgradeFrom:   upgradeFrom,
		Connections:   []version.ConnectionSpec{{Name: "sample", Type: "postgres", URLParam: "DB_JDBC_URL", UserParam: "DB_USERNAME", PasswordParam: "DB_PASSWORD"}},
		Artifactory:   artifacts,
		Services:      services,
		Parameters:    params,
		Scripts:       scriptDefs,
	}

	var pubKey ed25519.PublicKey
	if len(opts.SigningKey) == ed25519.PrivateKeySize {
		canonical, err := json.Marshal(v2)
		if err != nil {
			return nil, err
		}
		sig := ed25519.Sign(opts.SigningKey, canonical)
		v2.Signature = base64.StdEncoding.EncodeToString(sig)
		v2.SignatureAlg = "Ed25519"
		pubKey = opts.SigningKey.Public().(ed25519.PublicKey)
	}

	v2Bytes, err := json.MarshalIndent(v2, "", "  ")
	if err != nil {
		return nil, err
	}

	v2Path := filepath.Join(prodDir, "manifest-v2.json")
	if err := os.WriteFile(v2Path, v2Bytes, 0o600); err != nil {
		return nil, err
	}

	return &BuiltVersion{
		Version:        release,
		RootDir:        rootDir,
		ProductDir:     prodDir,
		ManifestV2Path: v2Path,
		ManifestV2:     v2,
		Templates:      templates,
		Scripts:        scriptsMap,
		PublicKey:      pubKey,
	}, nil
}
