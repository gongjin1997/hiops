package legacyappmodel

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type ComponentPort struct {
	Name       string `json:"name"`
	Port       int    `json:"port"`
	TargetPort int    `json:"targetPort"`
	Protocol   string `json:"protocol,omitempty"`
}

type ComponentKubeConfig struct {
	Endpoint      string          `json:"endpoint"`
	Namespace     string          `json:"namespace"`
	Authorization string          `json:"authorization"`
	CAPEM         string          `json:"caPEM,omitempty"`
	ServicePorts  []ComponentPort `json:"servicePorts,omitempty"`
	ServiceTypes  []string        `json:"serviceTypes,omitempty"`
	ImagePrefixes []string        `json:"imagePrefixes,omitempty"`
}

type componentKube struct {
	endpoint, namespace, authorization string
	client                             *http.Client
	ports                              []ComponentPort
	serviceTypes, imagePrefixes        []string
}

const (
	componentAttemptKey = "liveops.io/component-attempt"
	componentSpecKey    = "liveops.io/component-spec"
	componentNameKey    = "app.kubernetes.io/name"
)

var (
	errComponentKubeConfig = modelError("Kubernetes 执行目标登记无效")
	errComponentKubeSpec   = modelError("组件的镜像、资源或服务与 Kubernetes 目标登记不符")
	errComponentKubeRead   = modelError("无法核对已登记 Kubernetes 目标的组件回执")
	componentDNSLabel      = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	componentImagePath     = regexp.MustCompile(`^[a-z0-9]+(?:[._-]+[a-z0-9]+)*$`)
	componentRegistryHost  = regexp.MustCompile(`^[a-z0-9]+(?:[.-][a-z0-9]+)*(?::[0-9]{1,5})?$`)
	componentImageTag      = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
	componentImageDigest   = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
	componentUID           = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)
)

func newComponentKube(cfg ComponentKubeConfig, client *http.Client) (*componentKube, error) {
	endpoint, err := url.Parse(cfg.Endpoint)
	if err != nil || len(cfg.Endpoint) > 2048 || endpoint.Scheme != "https" || endpoint.Hostname() == "" ||
		endpoint.User != nil || endpoint.Opaque != "" || endpoint.ForceQuery || endpoint.RawQuery != "" ||
		strings.Contains(cfg.Endpoint, "#") || (endpoint.Path != "" && endpoint.Path != "/") ||
		!componentDNSLabel.MatchString(cfg.Namespace) ||
		!validCSBHeader(cfg.Authorization) || len(cfg.ImagePrefixes) > 64 ||
		len(cfg.ServicePorts) > 16 || len(cfg.ServiceTypes) > 3 || len(cfg.CAPEM) > 1<<16 {
		return nil, errComponentKubeConfig
	}
	seen := make(map[string]bool)
	for _, prefix := range cfg.ImagePrefixes {
		if !strings.HasSuffix(prefix, "/") || !validComponentImage(strings.TrimSuffix(prefix, "/"), false) || seen[prefix] {
			return nil, errComponentKubeConfig
		}
		seen[prefix] = true
	}
	ports := slices.Clone(cfg.ServicePorts)
	seenPorts, seenNames := make(map[string]bool), make(map[string]bool)
	for i, port := range ports {
		if port.Protocol == "" {
			port.Protocol = "TCP"
			ports[i] = port
		}
		portKey := port.Protocol + "/" + strconv.Itoa(port.Port)
		if !componentDNSLabel.MatchString(port.Name) || len(port.Name) > 15 || !componentImagePortName(port.Name) ||
			port.Port < 1 || port.Port > 65535 || port.TargetPort < 1 || port.TargetPort > 65535 ||
			(port.Protocol != "TCP" && port.Protocol != "UDP") || seenNames[port.Name] || seenPorts[portKey] {
			return nil, errComponentKubeConfig
		}
		seenNames[port.Name], seenPorts[portKey] = true, true
	}
	slices.SortFunc(ports, func(a, b ComponentPort) int { return strings.Compare(a.Name, b.Name) })
	seenTypes := make(map[string]bool)
	for _, kind := range cfg.ServiceTypes {
		if (kind != "ClusterIP" && kind != "NodePort" && kind != "LoadBalancer") || seenTypes[kind] ||
			(kind != "ClusterIP" && len(ports) == 0) {
			return nil, errComponentKubeConfig
		}
		seenTypes[kind] = true
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if cfg.CAPEM != "" {
		tlsConfig.RootCAs = x509.NewCertPool()
		if !tlsConfig.RootCAs.AppendCertsFromPEM([]byte(cfg.CAPEM)) {
			return nil, errComponentKubeConfig
		}
	}
	const timeout = 10 * time.Second
	fixed := http.Client{Timeout: timeout, Transport: &http.Transport{
		DialContext: (&net.Dialer{Timeout: timeout}).DialContext, TLSClientConfig: tlsConfig,
		TLSHandshakeTimeout: timeout, ResponseHeaderTimeout: timeout, MaxResponseHeaderBytes: 32 << 10,
		DisableCompression: true, DisableKeepAlives: true,
	}}
	if client != nil {
		fixed = *client
		if fixed.Timeout == 0 {
			fixed.Timeout = timeout
		}
	}
	fixed.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &componentKube{endpoint: csbSite(endpoint), namespace: cfg.Namespace, authorization: cfg.Authorization, client: &fixed,
		ports: ports, serviceTypes: slices.Clone(cfg.ServiceTypes), imagePrefixes: slices.Clone(cfg.ImagePrefixes)}, nil
}

func componentImagePortName(name string) bool {
	return strings.ContainsFunc(name, func(r rune) bool { return r >= 'a' && r <= 'z' }) && !strings.Contains(name, "--")
}

func validComponentImage(image string, reference bool) bool {
	if len(image) < 1 || len(image) > 512 {
		return false
	}
	name := image
	if reference {
		if repo, digest, present := strings.Cut(name, "@"); present {
			if !componentImageDigest.MatchString(digest) {
				return false
			}
			name = repo
		}
	}
	first, rest, hasRepository := strings.Cut(name, "/")
	explicitRegistry := strings.ContainsAny(first, ".:") || first == "localhost"
	if explicitRegistry && (hasRepository || !reference) {
		if !componentRegistryHost.MatchString(first) {
			return false
		}
		if _, port, present := strings.Cut(first, ":"); present {
			n, err := strconv.ParseUint(port, 10, 16)
			if err != nil || n == 0 {
				return false
			}
		}
		if !hasRepository {
			return true
		}
		name = rest
	}
	if reference {
		if repo, tag, present := strings.Cut(name, ":"); present {
			if !componentImageTag.MatchString(tag) {
				return false
			}
			name = repo
		}
	}
	for _, segment := range strings.Split(name, "/") {
		if !componentImagePath.MatchString(segment) {
			return false
		}
	}
	return true
}

func (k *componentKube) request(ctx context.Context, method, collection, name string, body document, expected int) (document, int) {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return nil, 0
		}
	}
	endpoint := strings.TrimSuffix(k.endpoint, "/") + collection
	if name != "" {
		endpoint += "/" + url.PathEscape(name)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, 0
	}
	req.GetBody = nil
	req.Header.Set("Authorization", k.authorization)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	r, err := k.client.Do(req)
	if err != nil {
		return nil, 0
	}
	defer r.Body.Close()
	if r.StatusCode != expected {
		return nil, r.StatusCode
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxCSBStackBody+1))
	if err != nil || len(raw) > maxCSBStackBody || !utf8.Valid(raw) {
		return nil, 0
	}
	if _, ok := ecrObject(raw); !ok {
		return nil, 0
	}
	var out document
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, 0
	}
	return out, r.StatusCode
}

func componentKubeDenied(status int) bool {
	switch status {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
		http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity:
		return true
	default:
		return false
	}
}
