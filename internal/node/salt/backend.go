package salt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"hiops/internal/keyring"
)

var ErrSaltUpstream = errors.New("已登记 Salt 主控的认证或探测未确认")

// TokenCacheCapacity bounds the master tokens one backend keeps. When it is
// full, the completed token that expires first is evicted; a login still in
// flight is never evicted.
const TokenCacheCapacity = 128

// A backend belongs to one environment/application router. Its cache never
// leaves the process, and each entry is tied to a stored master revision.
type SaltBackend struct {
	environment string
	key         string
	http        *http.Client
	mu          sync.Mutex
	cache       map[saltMasterKey]*saltToken
	now         func() time.Time
}

type saltMasterKey struct {
	id, revision int64
	canonicalV1  bool
}
type saltToken struct {
	value     string
	expires   time.Time
	done      chan struct{}
	notBefore time.Time
}

// BackendOption customizes a SaltBackend at construction time.
type BackendOption func(*SaltBackend)

// WithHTTPClient replaces the client used to reach registered masters. The
// default client has short timeouts and never follows redirects; a replacement
// must keep both properties. Tests use it to talk to a local fixture server.
func WithHTTPClient(client *http.Client) BackendOption {
	return func(s *SaltBackend) {
		if client != nil {
			s.http = client
		}
	}
}

// WithClock replaces the clock used for token expiry and failure backoff.
func WithClock(now func() time.Time) BackendOption {
	return func(s *SaltBackend) {
		if now != nil {
			s.now = now
		}
	}
}

func NewSaltBackend(environment, key string, options ...BackendOption) *SaltBackend {
	s := &SaltBackend{environment: environment, key: key, cache: make(map[saltMasterKey]*saltToken), now: time.Now}
	for _, option := range options {
		option(s)
	}
	return s
}

func (s *SaltBackend) Login(ctx context.Context, m SaltMaster) error {
	_, err := s.token(ctx, m, nil)
	return err
}

func (s *SaltBackend) token(ctx context.Context, m SaltMaster, rejected *saltToken) (*saltToken, error) {
	key := saltMasterKey{id: m.ID, revision: m.Revision, canonicalV1: m.canonicalV1}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		s.mu.Lock()
		now := s.now()
		entry := s.cache[key]
		if entry != nil && entry.done != nil {
			wait := entry.done
			s.mu.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-wait:
				continue
			}
		}
		if entry != nil && entry != rejected && now.Before(entry.expires) {
			s.mu.Unlock()
			return entry, nil
		}
		if entry != nil && now.Before(entry.notBefore) {
			s.mu.Unlock()
			return nil, ErrSaltUpstream
		}
		if entry == nil && len(s.cache) >= TokenCacheCapacity {
			var evict saltMasterKey
			var oldest *saltToken
			for k, v := range s.cache {
				if v.done != nil {
					continue
				}
				if k.id == key.id || !now.Before(v.expires) && !now.Before(v.notBefore) {
					delete(s.cache, k)
					continue
				}
				if oldest == nil || v.expires.Before(oldest.expires) {
					evict, oldest = k, v
				}
			}
			if len(s.cache) >= TokenCacheCapacity {
				if oldest == nil {
					s.mu.Unlock()
					return nil, ErrSaltUpstream
				}
				delete(s.cache, evict)
			}
		}
		entry = &saltToken{done: make(chan struct{})}
		s.cache[key] = entry
		s.mu.Unlock()

		value, expiry, err := s.fetch(ctx, m)
		s.mu.Lock()
		entry.value, entry.expires = value, expiry
		if err != nil {
			entry.notBefore = s.now().Add(time.Second)
		}
		close(entry.done)
		entry.done = nil
		s.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return entry, nil
	}
}

func (s *SaltBackend) fetch(ctx context.Context, m SaltMaster) (string, time.Time, error) {
	var none time.Time
	password, err := keyring.OpenCredential(s.key, keyring.SaltMasterOwner(s.environment, m.ID, m.ip, m.canonicalV1), m.credential)
	if err != nil || password == "" {
		return "", none, ErrSaltUpstream
	}
	var login struct {
		Return []struct {
			Token  string  `json:"token"`
			Expire float64 `json:"expire"`
		} `json:"return"`
	}
	body := map[string]string{"username": m.user, "password": password, "eauth": m.module}
	status, err := s.request(ctx, m, "/login", "", body, &login)
	if err != nil || status != http.StatusOK || len(login.Return) != 1 {
		return "", none, ErrSaltUpstream
	}
	token := login.Return[0].Token
	if len(token) == 0 || len(token) > 1024 {
		return "", none, ErrSaltUpstream
	}
	for _, c := range token {
		if c < 0x21 || c > 0x7e {
			return "", none, ErrSaltUpstream
		}
	}
	now := s.now()
	exp := login.Return[0].Expire
	if exp <= float64(now.UnixNano())/1e9 || exp > float64(now.Add(365*24*time.Hour).Unix()) {
		return "", none, ErrSaltUpstream
	}
	// Reacquire shortly before upstream expiry or after five minutes in this
	// process, whichever comes first. Permit valid short leases as well.
	expires := time.Unix(0, int64(exp*1e9))
	life := expires.Sub(now)
	expires = now.Add(min(life-min(5*time.Second, life/10), 5*time.Minute))
	return token, expires, nil
}

func (s *SaltBackend) Ping(ctx context.Context, target SaltTarget) (bool, error) {
	if !ValidMinionID(target.Minion) {
		return false, ErrSaltUpstream
	}
	token, err := s.token(ctx, target.Master, nil)
	if err != nil {
		return false, err
	}
	online, status, err := s.ping(ctx, target, token.value)
	if status != http.StatusUnauthorized {
		return online, err
	}
	token, err = s.token(ctx, target.Master, token)
	if err != nil {
		return false, err
	}
	online, _, err = s.ping(ctx, target, token.value)
	return online, err
}

func (s *SaltBackend) ping(ctx context.Context, target SaltTarget, token string) (bool, int, error) {
	body := []map[string]any{{"client": "local", "fun": "test.ping", "tgt_type": "list", "tgt": []string{target.Minion}}}
	var out struct {
		Return []map[string]json.RawMessage `json:"return"`
	}
	status, err := s.request(ctx, target.Master, "/", token, body, &out)
	if err != nil || status != http.StatusOK || len(out.Return) != 1 {
		return false, status, ErrSaltUpstream
	}
	if out.Return[0] == nil {
		return false, status, ErrSaltUpstream
	}
	value, found := out.Return[0][target.Minion]
	if len(out.Return[0]) == 0 {
		return false, status, nil
	}
	if !found || len(out.Return[0]) != 1 || string(value) != "true" && string(value) != "false" {
		return false, status, ErrSaltUpstream
	}
	return string(value) == "true", status, nil
}

func (s *SaltBackend) request(ctx context.Context, m SaltMaster, suffix, token string, in, out any) (int, error) {
	return s.requestWithLimit(ctx, m, suffix, token, in, out, 64<<10)
}

func (s *SaltBackend) requestWithLimit(ctx context.Context, m SaltMaster, suffix, token string, in, out any, limit int64) (int, error) {
	if !usableSaltEndpoint(m.endpoint) {
		return 0, ErrSaltUpstream
	}
	data, err := json.Marshal(in)
	if err != nil {
		return 0, ErrSaltUpstream
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.endpoint+suffix, bytes.NewReader(data))
	if err != nil {
		return 0, ErrSaltUpstream
	}
	req.GetBody = nil
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("requstIp", m.ip)
	if token != "" {
		req.Header.Set("X-Auth-Token", token)
	}
	client := s.http
	if client == nil {
		client = saltMasterClient(m.endpoint)
	}
	// Only the inspection's per-host file observation needs to distinguish
	// transport timeouts from unavailable evidence. Exclude login and retries
	// that never reached a request. Other callers keep their original errors.
	var observation *fileObservation
	if suffix == "/" {
		observation, _ = ctx.Value(fileObservationKey{}).(*fileObservation)
		if observation != nil && ctx.Err() != nil {
			return 0, ErrSaltUpstream
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		observation.observe(err)
		return 0, ErrSaltUpstream
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, ErrSaltUpstream
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	observation.observe(err)
	if err != nil || int64(len(body)) > limit || json.Unmarshal(body, out) != nil {
		return resp.StatusCode, ErrSaltUpstream
	}
	return resp.StatusCode, nil
}
