package platform

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
)

type directBasementTarget struct {
	AssetID  string `json:"assetId"`
	Name     string `json:"hostName"`
	Address  string `json:"hostIp"`
	MinionID string `json:"minionId"`
}

type directBasementConfig struct {
	AppID          string                 `json:"appId"`
	LoginURL       string                 `json:"loginUrl"`
	PingURL        string                 `json:"pingUrl"`
	CredentialFile string                 `json:"credentialFile"`
	Targets        []directBasementTarget `json:"targets"`
}

// DirectBasement is a fixed, environment-owned connection for the original
// Basement login and synchronous Minion health request.
type DirectBasement struct {
	config      directBasementConfig
	fingerprint string
	client      *http.Client
	mu          sync.Mutex
	cached      basementCredential
}

var directBasementMinion = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,252}$`)

func DecodeDirectBasement(raw string) (map[string]*DirectBasement, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	bad := errors.New("invalid direct Basement configuration")
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return nil, bad
	}
	connections := make(map[string]*DirectBasement)
	for decoder.More() {
		key, err := decoder.Token()
		project, valid := key.(string)
		if err != nil || !valid || !validSaltSelector(project) || len(connections) >= 1000 || connections[project] != nil {
			return nil, bad
		}
		var c directBasementConfig
		if err := decoder.Decode(&c); err != nil || !validSaltSelector(c.AppID) ||
			!filepath.IsAbs(c.CredentialFile) || filepath.Clean(c.CredentialFile) != c.CredentialFile ||
			len(c.Targets) == 0 || len(c.Targets) > 32 {
			return nil, bad
		}
		origin := basementOrigin(c.LoginURL)
		if origin == "" || origin != basementOrigin(c.PingURL) || c.LoginURL == c.PingURL {
			return nil, bad
		}
		selectors, minions := make(map[string]string), make(map[string]bool)
		for _, target := range c.Targets {
			address, err := netip.ParseAddr(target.Address)
			if !validSaltSelector(target.AssetID) || !directBasementMinion.MatchString(target.Name) ||
				!directBasementMinion.MatchString(target.MinionID) || err != nil || address.Zone() != "" ||
				address.IsUnspecified() || address.IsMulticast() || address.String() != target.Address || minions[target.MinionID] {
				return nil, bad
			}
			minions[target.MinionID] = true
			for _, selector := range []string{target.AssetID, target.Name, target.Address} {
				if previous, exists := selectors[selector]; exists && previous != target.AssetID {
					return nil, bad
				}
				selectors[selector] = target.AssetID
			}
		}
		if len(minions) != len(c.Targets) || len(selectors) < len(c.Targets) {
			return nil, bad
		}
		assetIDs := make(map[string]bool, len(c.Targets))
		for _, target := range c.Targets {
			if assetIDs[target.AssetID] {
				return nil, bad
			}
			assetIDs[target.AssetID] = true
		}
		serialized, _ := json.Marshal(c)
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.Proxy = nil
		connections[project] = &DirectBasement{
			config: c, fingerprint: releaseHash(serialized),
			client: &http.Client{
				Transport: transport, Timeout: 10 * time.Second,
				CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			},
		}
	}
	if end, err := decoder.Token(); err != nil || end != json.Delim('}') || decoder.Decode(new(any)) != io.EOF || len(connections) == 0 {
		return nil, bad
	}
	return connections, nil
}

func basementOrigin(raw string) string {
	value, err := url.Parse(raw)
	if err != nil || value.Scheme != "https" || value.Hostname() == "" || value.User != nil || value.Opaque != "" ||
		value.Fragment != "" || value.RawQuery != "" || value.ForceQuery {
		return ""
	}
	port := value.Port()
	if port == "" {
		port = "443"
	}
	return net.JoinHostPort(strings.ToLower(value.Hostname()), port)
}

func basementReadSecret(path string) (string, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|basementOpenFlags, 0)
	bad := errors.New("direct Basement credential unavailable")
	if err != nil {
		return "", bad
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 || !basementSecretOwner(info) {
		return "", bad
	}
	data, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil || len(data) > 4096 {
		return "", bad
	}
	value := strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")
	if !basementHeaderValue(value) {
		return "", bad
	}
	return value, nil
}

func basementHeaderValue(value string) bool {
	if value == "" || len(value) > 4096 || strings.TrimSpace(value) != value {
		return false
	}
	for _, char := range value {
		if char < 32 || char > 126 {
			return false
		}
	}
	return true
}

// These files are supplied by the operator and may be atomically rotated.
const basementOpenFlags = syscall.O_NOFOLLOW | syscall.O_NONBLOCK

func basementSecretOwner(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && (stat.Uid == 0 || stat.Uid == uint32(os.Geteuid()))
}

func basementPingRequest(minion, endpoint string) any {
	// The original sync operation serializes its fixed request URL into the
	// JSON body before adding headers or requestType to the internal envelope.
	return map[string]any{"agents": []string{minion}, "requestURL": endpoint}
}

func basementPingResult(raw []byte, minion string) (bool, error) {
	var response struct {
		Status json.RawMessage            `json:"status"`
		Data   map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &response); err != nil || len(response.Data) != 1 ||
		(string(response.Status) != "0" && string(response.Status) != `"0"`) {
		return false, errDirectBasement
	}
	switch string(response.Data[minion]) {
	case "true":
		return true, nil
	case "false":
		return false, nil
	default:
		return false, errDirectBasement
	}
}
