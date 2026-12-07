package nodeagent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"time"

	"liveops/internal/nodeprovision"
)

func runProvisionedRole(ctx context.Context, opts Options, path string) error {
	cfg, err := readLocalProvisionJSON[nodeprovision.RoleConfig](path)
	if err != nil || !nodeprovision.ValidRoleConfig(cfg) {
		return errors.New("读取节点角色拓扑失败")
	}
	a, err := newAgent(opts)
	if err != nil {
		return err
	}
	peer := http.NewServeMux()
	for _, port := range cfg.Ports {
		listener, err := net.Listen("tcp", net.JoinHostPort(cfg.Address, strconv.Itoa(port)))
		if err != nil {
			return err
		}
		defer listener.Close()
		server := &http.Server{
			Handler: peer, ReadHeaderTimeout: 2 * time.Second, WriteTimeout: 4 * time.Second,
			ReadTimeout: 3 * time.Second, IdleTimeout: 7 * time.Second, MaxHeaderBytes: 8 << 10,
		}
		defer server.Close()
		go server.Serve(listener)
	}
	peer.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	if cfg.Role == "router" {
		peer.HandleFunc("POST "+nodeprovision.PeerEventPath, a.relayRoleEvent)
	}
	if err = a.reportProvisionRoleBoot(ctx, cfg.Role, func(nonce string) error {
		if cfg.Parent <= 0 {
			return nil
		}
		return a.sendRoleEvent(ctx, cfg, nonce)
	}); err != nil {
		return err
	}
	nonce := os.Getenv(provisionBootNonce)
	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if cfg.Parent <= 0 || a.sendRoleEvent(ctx, cfg, nonce) == nil {
				poll, cancel := context.WithTimeout(ctx, 5*time.Second)
				_ = a.roleControl(poll, nodeprovision.RoleHealthPath, nodeprovision.RoleEvent{ID: nonce, Role: cfg.Role}, nil)
				cancel()
			}
		}
	}
}

func (a *agent) roleControl(ctx context.Context, path string, event nodeprovision.RoleEvent, response *nodeprovision.RoleEvent) error {
	return a.roleControlHeaders(ctx, path, event, response, nil)
}

func (a *agent) roleControlHeaders(ctx context.Context, path string, event nodeprovision.RoleEvent, response *nodeprovision.RoleEvent, headers http.Header) error {
	raw, err := json.Marshal(event)
	if err != nil {
		return err
	}
	reply, err := a.requestHeaders(ctx, http.MethodPost, path, "", bytes.NewReader(raw), headers)
	if err != nil {
		return err
	}
	defer reply.Body.Close()
	if response == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(reply.Body, 4096)).Decode(response)
}

func (a *agent) sendRoleEvent(ctx context.Context, cfg nodeprovision.RoleConfig, nonce string) error {
	limit, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var event nodeprovision.RoleEvent
	err := retryRoleAcknowledgment(limit, func(attempt context.Context) error {
		return a.roleControl(attempt, nodeprovision.RoleEventRequestPath, nodeprovision.RoleEvent{ID: nonce, Role: cfg.Role}, &event)
	})
	if err != nil {
		return err
	}
	if !nodeprovision.ValidDigest(event.ID) || event.Role != "" {
		return errors.New("无效的父路由事件编号")
	}
	body, err := json.Marshal(event)
	if err != nil {
		return err
	}
	address := (&url.URL{Scheme: "http", Host: cfg.ParentAddress, Path: nodeprovision.PeerEventPath}).String()
	// The peer receives only a short-lived, parent-bound event identifier.
	// The agent credential continues to go exclusively to the control plane.
	client := &http.Client{Transport: &rolePeerTransport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	// Reuse the same event if the parent committed it before losing the reply.
	return retryRoleAcknowledgment(limit, func(attempt context.Context) error {
		req, err := http.NewRequestWithContext(attempt, http.MethodPost, address, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		reply, err := client.Do(req)
		if err != nil {
			return err
		}
		defer reply.Body.Close()
		if reply.StatusCode != http.StatusNoContent {
			return &responseError{reply.StatusCode}
		}
		return nil
	})
}

func retryRoleAcknowledgment(ctx context.Context, send func(context.Context) error) error {
	const maxAttempts = 3
	for attempt := 1; ; attempt++ {
		call, cancel := context.WithTimeout(ctx, 2*time.Second)
		err := send(call)
		cancel()
		if err == nil || attempt == maxAttempts {
			return err
		}
		var rejection *responseError
		if errors.As(err, &rejection) && rejection.code < 500 && rejection.code != http.StatusRequestTimeout &&
			rejection.code != http.StatusConflict && rejection.code != http.StatusTooManyRequests {
			return err
		}
		delay := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			delay.Stop()
			return ctx.Err()
		case <-delay.C:
		}
	}
}

var rolePeerTransport = http.Transport{MaxIdleConnsPerHost: 2, MaxIdleConns: 8, IdleConnTimeout: 30 * time.Second}

func (a *agent) relayRoleEvent(w http.ResponseWriter, r *http.Request) {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	decoder.DisallowUnknownFields()
	var event nodeprovision.RoleEvent
	if err := decoder.Decode(&event); err != nil || decoder.Decode(new(any)) != io.EOF ||
		!nodeprovision.ValidDigest(event.ID) || event.Role != "" {
		http.Error(w, "invalid role event", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	nonce := os.Getenv(provisionBootNonce)
	if !nodeprovision.ValidDigest(nonce) {
		http.Error(w, "missing parent boot evidence", http.StatusConflict)
		return
	}
	headers := make(http.Header)
	headers.Set(nodeprovision.ParentBootHeader, nonce)
	if err := a.roleControlHeaders(ctx, nodeprovision.RoleEventReceivePath, event, nil, headers); err != nil {
		http.Error(w, "role event rejected", http.StatusConflict)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
