package environment

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"hiops/internal/keyring"
	"hiops/internal/outbound"

	"gopkg.in/yaml.v3"
)

const IntegrationKindK8sCluster = "k8s_cluster"

// K8sClusterConfig stores non-secret Kubernetes cluster connection settings in env_integrations.config.
type K8sClusterConfig struct {
	APIServer             string `json:"apiServer"`
	Namespace             string `json:"namespace"`
	CACertPEM             string `json:"caCertPem,omitempty"`
	ImageRegistryHost     string `json:"imageRegistryHost,omitempty"`
	RolloutTimeoutSeconds int    `json:"rolloutTimeoutSeconds,omitempty"`
	AllowInsecureTLS      bool   `json:"allowInsecureTls,omitempty"`
}

// K8sClusterSecret stores encrypted Kubernetes cluster credentials in env_integrations.secret_enc (writeOnly).
type K8sClusterSecret struct {
	BearerToken   string `json:"bearerToken,omitempty"`
	ClientCertPEM string `json:"clientCertPem,omitempty"`
	ClientKeyPEM  string `json:"clientKeyPem,omitempty"`
	Kubeconfig    string `json:"kubeconfig,omitempty"`
}

// ResolvedK8sCluster is the decrypted runtime K8s connection used directly by platform server code (Decision D1).
type ResolvedK8sCluster struct {
	Scope                 string
	APIServer             string
	Namespace             string
	CACertPEM             string
	BearerToken           string
	ClientCertPEM         string
	ClientKeyPEM          string
	ImageRegistryHost     string
	RolloutTimeoutSeconds int
	AllowInsecureTLS      bool
}

type kubeconfigDoc struct {
	Clusters []struct {
		Name    string `yaml:"name"`
		Cluster struct {
			Server                   string `yaml:"server"`
			CertificateAuthorityData string `yaml:"certificate-authority-data"`
			InsecureSkipTLSVerify    bool   `yaml:"insecure-skip-tls-verify"`
		} `yaml:"cluster"`
	} `yaml:"clusters"`
	Users []struct {
		Name string `yaml:"name"`
		User struct {
			Token                 string `yaml:"token"`
			ClientCertificateData string `yaml:"client-certificate-data"`
			ClientKeyData         string `yaml:"client-key-data"`
		} `yaml:"user"`
	} `yaml:"users"`
	Contexts []struct {
		Name    string `yaml:"name"`
		Context struct {
			Namespace string `yaml:"namespace"`
		} `yaml:"context"`
	} `yaml:"contexts"`
}

// ParseKubeconfigYAML extracts server, CA, namespace, and credentials from a standard kubeconfig YAML.
func ParseKubeconfigYAML(raw string) (K8sClusterConfig, K8sClusterSecret, error) {
	var doc kubeconfigDoc
	if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
		return K8sClusterConfig{}, K8sClusterSecret{}, fmt.Errorf("kubeconfig YAML 解析失败: %w", err)
	}
	var cfg K8sClusterConfig
	var sec K8sClusterSecret
	if len(doc.Clusters) > 0 {
		cl := doc.Clusters[0].Cluster
		cfg.APIServer = strings.TrimRight(strings.TrimSpace(cl.Server), "/")
		cfg.AllowInsecureTLS = cl.InsecureSkipTLSVerify
		if b64 := strings.TrimSpace(cl.CertificateAuthorityData); b64 != "" {
			if decoded, err := base64.StdEncoding.DecodeString(b64); err == nil {
				cfg.CACertPEM = string(decoded)
			}
		}
	}
	if len(doc.Contexts) > 0 && strings.TrimSpace(doc.Contexts[0].Context.Namespace) != "" {
		cfg.Namespace = strings.TrimSpace(doc.Contexts[0].Context.Namespace)
	}
	if len(doc.Users) > 0 {
		u := doc.Users[0].User
		sec.BearerToken = strings.TrimSpace(u.Token)
		if b64 := strings.TrimSpace(u.ClientCertificateData); b64 != "" {
			if decoded, err := base64.StdEncoding.DecodeString(b64); err == nil {
				sec.ClientCertPEM = string(decoded)
			}
		}
		if b64 := strings.TrimSpace(u.ClientKeyData); b64 != "" {
			if decoded, err := base64.StdEncoding.DecodeString(b64); err == nil {
				sec.ClientKeyPEM = string(decoded)
			}
		}
	}
	if cfg.APIServer == "" {
		return K8sClusterConfig{}, K8sClusterSecret{}, errors.New("kubeconfig 中缺少 clusters[0].cluster.server")
	}
	return cfg, sec, nil
}

func validateK8sClusterIntegration(
	ctx context.Context,
	scope, kind string,
	enabled bool,
	rawConfig, rawCreds map[string]any,
	existingConfig, existingSecret []byte,
	hasExisting bool,
	credKey string,
) ([]byte, []byte, error) {
	for _, forbidden := range []string{"bearerToken", "clientKeyPem", "kubeconfig"} {
		if v, ok := rawConfig[forbidden]; ok && strings.TrimSpace(fmt.Sprint(v)) != "" {
			return nil, nil, fmt.Errorf("容器集群凭据字段 %s 必须通过 credentials 提交，不能写入 config", forbidden)
		}
	}
	b, err := json.Marshal(rawConfig)
	if err != nil {
		return nil, nil, errors.New("容器集群配置格式无效")
	}
	var cfg K8sClusterConfig
	if err := json.Unmarshal(b, &cfg); err != nil {
		return nil, nil, errors.New("容器集群配置格式无效")
	}
	cfg.APIServer = strings.TrimRight(strings.TrimSpace(cfg.APIServer), "/")
	cfg.Namespace = strings.TrimSpace(cfg.Namespace)
	cfg.CACertPEM = strings.TrimSpace(cfg.CACertPEM)
	cfg.ImageRegistryHost = strings.TrimSpace(cfg.ImageRegistryHost)

	var sec K8sClusterSecret
	hasNewCreds := rawCreds != nil
	if hasNewCreds {
		cb, _ := json.Marshal(rawCreds)
		if err := json.Unmarshal(cb, &sec); err != nil {
			return nil, nil, errors.New("Kubernetes 集群凭据格式无效")
		}
		if strings.TrimSpace(sec.Kubeconfig) != "" {
			kCfg, kSec, perr := ParseKubeconfigYAML(sec.Kubeconfig)
			if perr != nil {
				return nil, nil, perr
			}
			if cfg.APIServer == "" {
				cfg.APIServer = kCfg.APIServer
			}
			if cfg.CACertPEM == "" {
				cfg.CACertPEM = kCfg.CACertPEM
			}
			if cfg.Namespace == "" {
				cfg.Namespace = kCfg.Namespace
			}
			if sec.BearerToken == "" {
				sec.BearerToken = kSec.BearerToken
			}
			if sec.ClientCertPEM == "" {
				sec.ClientCertPEM = kSec.ClientCertPEM
			}
			if sec.ClientKeyPEM == "" {
				sec.ClientKeyPEM = kSec.ClientKeyPEM
			}
		}
	}

	if cfg.Namespace == "" {
		cfg.Namespace = "default"
	}
	if cfg.RolloutTimeoutSeconds <= 0 {
		cfg.RolloutTimeoutSeconds = 180
	}
	if cfg.CACertPEM != "" {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM([]byte(cfg.CACertPEM)) {
			return nil, nil, errors.New("Kubernetes CA 证书 PEM 格式无效")
		}
	}

	if enabled || cfg.APIServer != "" {
		u, err := url.Parse(cfg.APIServer)
		if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") || u.RawQuery != "" || u.Fragment != "" {
			return nil, nil, errors.New("Kubernetes API Server 地址无效")
		}
		purpose := outbound.Purpose{Name: "k8s-cluster", PlatformPurpose: "k8s_cluster"}
		if scope == IntegrationScopePlatform {
			purpose.Registered = []string{cfg.APIServer}
		}
		if err := outbound.CheckPurposeURLForSave(ctx, nil, purpose, cfg.APIServer); err != nil {
			return nil, nil, fmt.Errorf("Kubernetes API Server 地址未通过出站安全校验：%w", err)
		}
	}

	var sealed []byte
	if hasNewCreds {
		sec.BearerToken = strings.TrimSpace(sec.BearerToken)
		sec.ClientCertPEM = strings.TrimSpace(sec.ClientCertPEM)
		sec.ClientKeyPEM = strings.TrimSpace(sec.ClientKeyPEM)
		if sec.BearerToken == "" && (sec.ClientCertPEM == "" || sec.ClientKeyPEM == "") {
			return nil, nil, errors.New("Kubernetes 集群凭据必须提供 bearerToken、客户端证书或 kubeconfig")
		}
		if sec.ClientCertPEM != "" && sec.ClientKeyPEM != "" {
			if _, err := tls.X509KeyPair([]byte(sec.ClientCertPEM), []byte(sec.ClientKeyPEM)); err != nil {
				return nil, nil, fmt.Errorf("Kubernetes 客户端证书与私钥不匹配: %w", err)
			}
		}
		plain, err := json.Marshal(sec)
		if err != nil {
			return nil, nil, err
		}
		sealed, err = keyring.SealCredential(credKey, integrationSecretOwner(scope, kind), string(plain))
		if err != nil {
			return nil, nil, errors.New("凭据加密密钥未配置，无法保存 Kubernetes 集群凭据")
		}
	} else if hasExisting && len(existingSecret) > 0 {
		var oldCfg K8sClusterConfig
		_ = json.Unmarshal(existingConfig, &oldCfg)
		if strings.TrimRight(strings.TrimSpace(oldCfg.APIServer), "/") != cfg.APIServer {
			return nil, nil, errors.New("修改 Kubernetes API Server 地址后，必须重新填写集群凭据")
		}
		sealed = existingSecret
	} else if enabled {
		return nil, nil, errors.New("启用 Kubernetes 集群集成时必须提供访问凭据")
	}

	outJSON, err := json.Marshal(cfg)
	return outJSON, sealed, err
}

func resolveK8sFromRow(row integrationRow, credKey string) (ResolvedK8sCluster, error) {
	var cfg K8sClusterConfig
	if err := json.Unmarshal(row.configRaw, &cfg); err != nil {
		return ResolvedK8sCluster{}, errors.New("Kubernetes 集群配置损坏")
	}
	res := ResolvedK8sCluster{
		Scope:                 row.scope,
		APIServer:             strings.TrimRight(strings.TrimSpace(cfg.APIServer), "/"),
		Namespace:             strings.TrimSpace(cfg.Namespace),
		CACertPEM:             cfg.CACertPEM,
		ImageRegistryHost:     strings.TrimSpace(cfg.ImageRegistryHost),
		RolloutTimeoutSeconds: cfg.RolloutTimeoutSeconds,
		AllowInsecureTLS:      cfg.AllowInsecureTLS,
	}
	if res.Namespace == "" {
		res.Namespace = "default"
	}
	if res.RolloutTimeoutSeconds <= 0 {
		res.RolloutTimeoutSeconds = 180
	}
	if len(row.secretEnc) > 0 {
		plain, err := keyring.OpenCredential(credKey, integrationSecretOwner(row.scope, row.kind), row.secretEnc)
		if err != nil {
			return ResolvedK8sCluster{}, errors.New("无法解密 Kubernetes 集群凭据")
		}
		var sec K8sClusterSecret
		if err := json.Unmarshal([]byte(plain), &sec); err != nil {
			return ResolvedK8sCluster{}, errors.New("Kubernetes 集群凭据格式损坏")
		}
		res.BearerToken = sec.BearerToken
		res.ClientCertPEM = sec.ClientCertPEM
		res.ClientKeyPEM = sec.ClientKeyPEM
	}
	return res, nil
}

// ResolveK8sCluster resolves the effective platform-controlled Kubernetes cluster integration
// for envID (environment override taking precedence over platform default, Decision D1).
func ResolveK8sCluster(ctx context.Context, db *sql.DB, credKey, envID string) (ResolvedK8sCluster, bool, error) {
	if db == nil {
		return ResolvedK8sCluster{}, false, nil
	}
	scopes := []string{IntegrationScopePlatform}
	if env := strings.TrimSpace(envID); env != "" && env != IntegrationScopePlatform {
		scopes = []string{env, IntegrationScopePlatform}
	}
	for _, sc := range scopes {
		row, ok, err := loadIntegrationRow(ctx, db, sc, IntegrationKindK8sCluster)
		if err != nil {
			return ResolvedK8sCluster{}, false, err
		}
		if !ok || !row.enabled {
			continue
		}
		resolved, err := resolveK8sFromRow(row, credKey)
		if err != nil {
			return ResolvedK8sCluster{}, false, err
		}
		if resolved.APIServer == "" {
			continue
		}
		// If imageRegistryHost is unset on the cluster, fall back to env/platform OCI registry host!
		if resolved.ImageRegistryHost == "" {
			if regRow, rok, _ := loadIntegrationRow(ctx, db, envID, IntegrationKindOCIRegistry); rok && regRow.enabled {
				var rc registryConfiguration
				if json.Unmarshal(regRow.configRaw, &rc) == nil && strings.TrimSpace(rc.URL) != "" {
					resolved.ImageRegistryHost = normalizeRegistryHost(rc.URL, rc.Namespace)
				}
			}
			if resolved.ImageRegistryHost == "" {
				if regRow, rok, _ := loadIntegrationRow(ctx, db, IntegrationScopePlatform, IntegrationKindOCIRegistry); rok && regRow.enabled {
					var rc registryConfiguration
					if json.Unmarshal(regRow.configRaw, &rc) == nil && strings.TrimSpace(rc.URL) != "" {
						resolved.ImageRegistryHost = normalizeRegistryHost(rc.URL, rc.Namespace)
					}
				}
			}
		}
		return resolved, true, nil
	}
	return ResolvedK8sCluster{}, false, nil
}

func normalizeRegistryHost(rawURL, namespace string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	host := strings.TrimSpace(rawURL)
	if err == nil && u.Host != "" {
		host = u.Host
	}
	host = strings.TrimRight(host, "/")
	ns := strings.Trim(strings.TrimSpace(namespace), "/")
	if ns != "" {
		return host + "/" + ns
	}
	return host
}

// BuildK8sHTTPClient constructs an outbound-policy-enforced HTTP client configured with
// the cluster's CA / client certificates for direct platform-to-K8s API calls (Decision D1).
func BuildK8sHTTPClient(cluster ResolvedK8sCluster, timeout time.Duration) (*http.Client, error) {
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	tlsCfg := &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: cluster.AllowInsecureTLS,
	}
	if cluster.CACertPEM != "" {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM([]byte(cluster.CACertPEM)) {
			return nil, errors.New("Kubernetes CA 证书无效")
		}
		tlsCfg.RootCAs = pool
	}
	if cluster.ClientCertPEM != "" && cluster.ClientKeyPEM != "" {
		cert, err := tls.X509KeyPair([]byte(cluster.ClientCertPEM), []byte(cluster.ClientKeyPEM))
		if err != nil {
			return nil, fmt.Errorf("加载 Kubernetes 客户端证书失败: %w", err)
		}
		tlsCfg.Certificates = []tls.Certificate{cert}
	}
	purpose := outbound.Purpose{Name: "k8s-cluster", PlatformPurpose: "k8s_cluster"}
	if cluster.Scope == IntegrationScopePlatform {
		purpose.Registered = []string{cluster.APIServer}
	}
	return outbound.NewClient(nil, purpose, timeout, outbound.WithTLSConfig(tlsCfg)), nil
}

// ProbeK8sCluster performs a live /version probe against a resolved Kubernetes cluster.
func ProbeK8sCluster(ctx context.Context, cluster ResolvedK8sCluster) error {
	client, err := BuildK8sHTTPClient(cluster, 10*time.Second)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cluster.APIServer+"/version", nil)
	if err != nil {
		return err
	}
	if cluster.BearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+cluster.BearerToken)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("无法连接 Kubernetes API Server: %w", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("Kubernetes API Server 返回异常状态码 HTTP %d", resp.StatusCode)
	}
	return nil
}

func probeK8sClusterIntegration(ctx context.Context, row integrationRow, credKey string) error {
	cluster, err := resolveK8sFromRow(row, credKey)
	if err != nil {
		return err
	}
	return ProbeK8sCluster(ctx, cluster)
}
