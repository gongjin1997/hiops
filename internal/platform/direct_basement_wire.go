package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"
)

type basementCredential struct {
	secretDigest string
	token        string
	expiry       time.Time
}

var errDirectBasement = errors.New("direct Basement observation unconfirmed")

func (b *DirectBasement) request(ctx context.Context, endpoint, token string, body any) (int, []byte, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return 0, nil, errDirectBasement
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return 0, nil, errDirectBasement
	}
	request.Header.Set("Content-Type", "application/json")
	if token != "" {
		request.Header.Set("X-Auth-Token", token)
	}
	response, err := b.client.Do(request)
	if err != nil {
		return 0, nil, errDirectBasement
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return response.StatusCode, nil, nil
	}
	result, err := io.ReadAll(io.LimitReader(response.Body, (64<<10)+1))
	if err != nil || len(result) > 64<<10 {
		return 0, nil, errDirectBasement
	}
	return response.StatusCode, result, nil
}

func (b *DirectBasement) upstreamToken(ctx context.Context, confirm func() error, rejected basementCredential) (basementCredential, error) {
	var empty basementCredential
	secret, err := basementReadSecret(b.config.CredentialFile)
	if err != nil {
		return empty, errDirectBasement
	}
	digest := releaseHash([]byte(secret))
	b.mu.Lock()
	cached := b.cached
	if rejected.token != "" && cached.token == rejected.token && cached.secretDigest == rejected.secretDigest {
		b.cached = empty
		cached = empty
	}
	b.mu.Unlock()
	if cached.secretDigest == digest && cached.expiry.After(time.Now()) {
		return cached, nil
	}
	if err := confirm(); err != nil {
		return empty, err
	}
	status, raw, err := b.request(ctx, b.config.LoginURL, "", map[string]string{"auth": secret, "eauth": "privetkey"})
	if err != nil || status != http.StatusOK {
		return empty, errDirectBasement
	}
	var response struct {
		Return []struct {
			Token  string          `json:"token"`
			Expire json.RawMessage `json:"expire"`
		} `json:"return"`
	}
	if err := json.Unmarshal(raw, &response); err != nil || len(response.Return) != 1 || !basementHeaderValue(response.Return[0].Token) {
		return empty, errDirectBasement
	}
	now := time.Now()
	expires := now.Add(5 * time.Minute)
	if raw := response.Return[0].Expire; len(raw) > 0 && string(raw) != "null" {
		var expiry json.Number
		if json.Unmarshal(raw, &expiry) != nil {
			return empty, errDirectBasement
		}
		numeric, err := strconv.ParseFloat(expiry.String(), 64)
		// Honor a usable epoch-seconds expiry. Old sites also omit it,
		// report zero, or send non-epoch fixture values.
		if err != nil || numeric < 0 || numeric > 4133980800 {
			return empty, errDirectBasement
		}
		if numeric >= 946684800 {
			at := time.Unix(int64(numeric), 0)
			if !at.After(now) {
				return empty, errDirectBasement
			}
			if expires.After(at) {
				expires = at
			}
		}
	}
	current, err := basementReadSecret(b.config.CredentialFile)
	if err != nil || releaseHash([]byte(current)) != digest {
		return empty, errDirectBasement
	}
	result := basementCredential{secretDigest: digest, token: response.Return[0].Token, expiry: expires}
	b.mu.Lock()
	b.cached = result
	b.mu.Unlock()
	return result, nil
}

func (b *DirectBasement) fixedPing(ctx context.Context, target directBasementTarget, confirm func() error) (bool, error) {
	var rejected basementCredential
	for attempt := 0; attempt < 2; attempt++ {
		if err := confirm(); err != nil {
			return false, err
		}
		credential, err := b.upstreamToken(ctx, confirm, rejected)
		if err != nil {
			return false, err
		}
		if err := confirm(); err != nil {
			return false, err
		}
		status, raw, err := b.request(ctx, b.config.PingURL, credential.token, basementPingRequest(target.MinionID, b.config.PingURL))
		if err != nil {
			return false, err
		}
		if status == http.StatusUnauthorized {
			if attempt == 0 {
				rejected = credential
				continue
			}
			b.mu.Lock()
			if b.cached == credential {
				b.cached = basementCredential{}
			}
			b.mu.Unlock()
		}
		if status != http.StatusOK {
			return false, errDirectBasement
		}
		current, err := basementReadSecret(b.config.CredentialFile)
		if err != nil || releaseHash([]byte(current)) != credential.secretDigest {
			return false, errDirectBasement
		}
		return basementPingResult(raw, target.MinionID)
	}
	return false, errDirectBasement
}
