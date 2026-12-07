package legacyappmodel

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

type subscriptionIngressBinding struct {
	Project string `json:"project"`
	AppID   string `json:"appId"`
	Actor   string `json:"actor"`
	Scope   string `json:"scope"`
	Service string `json:"service"`
	Digest  string `json:"sha256"`
	token   [sha256.Size]byte
}

type subscriptionIdentityKey struct{}

func WithSubscriptionIngress(provider *Provider, raw string) (*Provider, error) {
	if raw == "" {
		return provider, nil
	}
	invalid := errors.New("应用订购服务身份配置无效")
	if len(raw) > 64<<10 {
		return nil, invalid
	}
	reader := json.NewDecoder(strings.NewReader(raw))
	reader.DisallowUnknownFields()
	var bindings []subscriptionIngressBinding
	if err := reader.Decode(&bindings); err != nil || bindings == nil || len(bindings) > 128 || reader.Decode(new(any)) != io.EOF {
		return nil, invalid
	}
	seen := map[[sha256.Size]byte]bool{}
	for i := range bindings {
		item := &bindings[i]
		token, err := hex.DecodeString(item.Digest)
		if err != nil || len(token) != sha256.Size || !validCloudComputeID(item.Project) || !validCloudComputeID(item.AppID) ||
			!validCloudComputeID(item.Actor) || !validCloudComputeID(item.Service) ||
			item.Scope != "subscribe" && item.Scope != "resource-open" && item.Scope != csbSubscriptionScope {
			return nil, invalid
		}
		copy(item.token[:], token)
		if seen[item.token] {
			return nil, invalid
		}
		seen[item.token] = true
	}
	out := Provider{}
	if provider != nil {
		out = *provider
	}
	out.serviceIngress = bindings
	return &out, nil
}

func (s service) subscriptionAccess(scope string, userAccess func(http.Handler) http.Handler, op http.Handler) http.Handler {
	user := userAccess(op)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		binding, ok := s.subscriptionIdentity(r)
		if !ok {
			user.ServeHTTP(w, r)
			return
		}
		if binding.Scope != scope || scope == "subscribe" && r.PathValue("service") != binding.Service {
			writeReply(w, reply{Code: "201", Message: "当前服务身份未获此订购操作授权"})
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		service := r.Clone(context.WithValue(r.Context(), subscriptionIdentityKey{}, binding))
		service.SetPathValue("project", binding.Project)
		for _, header := range []string{"Authorization", "Cookie", "X-USER-APPID", "X-USER-APPNAME", "LiveOps-Role"} {
			service.Header.Del(header)
		}
		service.Header.Set("appid", binding.AppID)
		service.Header.Set("ops-appid", binding.AppID)
		service.Header.Set("userid", binding.Actor)
		service.Header.Set("operationby", binding.Actor)
		op.ServeHTTP(w, service)
	})
}

func (p *Provider) subscriptionCredential(r *http.Request) (subscriptionIngressBinding, bool) {
	if p == nil || len(p.serviceIngress) == 0 {
		return subscriptionIngressBinding{}, false
	}
	headers := r.Header.Values("Authorization")
	if len(headers) != 1 || len(headers[0]) > 4096 {
		return subscriptionIngressBinding{}, false
	}
	raw := headers[0]
	if len(raw) > 7 && strings.EqualFold(raw[:7], "Bearer ") {
		raw = raw[7:]
	}
	if len(raw) < 32 || strings.TrimSpace(raw) != raw || strings.ContainsAny(raw, "\r\n\x00") {
		return subscriptionIngressBinding{}, false
	}
	hash := sha256.Sum256([]byte(raw))
	for _, item := range p.serviceIngress {
		if subtle.ConstantTimeCompare(hash[:], item.token[:]) == 1 {
			return item, true
		}
	}
	return subscriptionIngressBinding{}, false
}

// SubscriptionPrincipal resolves the installation's fixed credential registration.
// Its environment, application and actor are authoritative for routing.
func (p *Provider) SubscriptionPrincipal(r *http.Request) (environment, app, actor string, ok bool) {
	binding, ok := p.subscriptionCredential(r)
	return binding.Project, binding.AppID, binding.Actor, ok
}

// SubscriptionIngressFor returns only identities registered for this environment.
// Installed deployment endpoints and their credentials stay in the installed scope.
func (p *Provider) SubscriptionIngressFor(environment, app string) *Provider {
	if p == nil {
		return nil
	}
	var local []subscriptionIngressBinding
	for _, item := range p.serviceIngress {
		if item.Project == environment && item.AppID == app {
			local = append(local, item)
		}
	}
	if len(local) == 0 {
		return nil
	}
	return &Provider{serviceIngress: local}
}

func (s service) subscriptionIdentity(r *http.Request) (subscriptionIngressBinding, bool) {
	binding, ok := s.provider.subscriptionCredential(r)
	return binding, ok && binding.Project == s.ingressProject && binding.AppID == s.ingressAppID
}

func preserveSubscriptionIdentity(r *http.Request, record document) {
	if ingress, ok := r.Context().Value(subscriptionIdentityKey{}).(subscriptionIngressBinding); ok {
		record["ingressActor"], record["ingressScope"], record["ingressService"] = ingress.Actor, ingress.Scope, ingress.Service
	}
}

func (p *Provider) allowsQueuedIngress(project, app string, item environmentWork) bool {
	if p == nil || item.ingressActor == "" || item.ingressActor != item.actor || item.ingressService == "" {
		return false
	}
	if (item.family != subscriptionFamily || item.ingressScope != "subscribe") &&
		(item.family != resourceOrderFamily || item.executor != hwcResourceExecutor || item.ingressScope != "resource-open") &&
		(item.family != resourceOrderFamily || !isNativeCSB(item.executor) || item.ingressScope != csbSubscriptionScope) {
		return false
	}
	for _, scope := range p.serviceIngress {
		if scope.Project == project && scope.AppID == app && scope.Actor == item.ingressActor && scope.Scope == item.ingressScope && scope.Service == item.ingressService {
			return true
		}
	}
	return false
}
