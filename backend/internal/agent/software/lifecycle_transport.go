package software

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

func (a *Manager) ServeLifecycleOnce(ctx context.Context) error {
	return a.serveServiceAction(ctx, agentproto.LifecycleClaimPath)
}

func (a *Manager) ServeInstalledServiceOnce(ctx context.Context) error {
	return a.serveServiceAction(ctx, agentproto.InstalledServicesClaimPath)
}

func (a *Manager) serveServiceAction(ctx context.Context, claimPath string) error {
	claimCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	response, err := a.Request(claimCtx, http.MethodPost, claimPath, "", nil)
	if err != nil {
		var result *transport.ResponseError
		if errors.As(err, &result) && result.Code == http.StatusNotFound {
			return nil
		}
		return err
	}
	decoder := json.NewDecoder(io.LimitReader(response.Body, 16<<10))
	decoder.DisallowUnknownFields()
	var item *agentproto.LifecycleWork
	if claimPath == agentproto.InstalledServicesClaimPath {
		var payload struct {
			Work *agentproto.LifecycleWork `json:"work"`
		}
		err = decoder.Decode(&payload)
		if err == nil && decoder.Decode(new(any)) != io.EOF {
			err = errors.New("已安装服务动作包含多余内容")
		}
		item = payload.Work
	} else {
		// Keep the legacy schema strict as the installed-service protocol evolves.
		var payload struct {
			Work *struct {
				ID          string `json:"id"`
				Lease       string `json:"lease"`
				Action      string `json:"action"`
				Application string `json:"application"`
				Environment string `json:"environment"`
			} `json:"work"`
		}
		err = decoder.Decode(&payload)
		if w := payload.Work; w != nil {
			item = &agentproto.LifecycleWork{ID: w.ID, Lease: w.Lease, Action: w.Action, Application: w.Application, Environment: w.Environment}
		}
	}
	response.Body.Close()
	if err != nil {
		return errors.New("本地服务动作格式无效")
	}

	if item == nil {
		return nil
	}
	if !transport.SafeComponent(item.ID, 128) || len(item.Lease) != 64 {
		return errors.New("本地服务动作无效")
	}
	var out agentproto.LifecycleResult
	if claimPath == agentproto.InstalledServicesClaimPath {
		if !validInstalledWork(item) {
			return errors.New("已安装服务动作无效")
		}
		out = a.ApplyInstalledService(ctx, item)
	} else {
		if !agentproto.ValidLifecycleAction(item.Action) {
			return errors.New("本地服务动作无效")
		}
		state, actionErr := a.ApplyLifecycle(ctx, item.Application, item.Environment, item.Action)
		out = agentproto.LifecycleResult{Lease: item.Lease, State: state, Success: actionErr == nil,
			Uncertain: errors.Is(actionErr, errLifecycleUncertain)}
	}
	data, err := json.Marshal(out)
	if err != nil {
		return err
	}
	reportCtx, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	response, err = a.Request(reportCtx, http.MethodPost, agentproto.LifecycleResultPath+item.ID, "", bytes.NewReader(data))
	if err != nil {
		return err
	}
	return response.Body.Close()
}
