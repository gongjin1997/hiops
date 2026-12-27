package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"time"

	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

type peerEndpoint struct {
	Node    string `json:"targetNode"`
	Address string `json:"address"`
	Port    int    `json:"port"`
}

func readPeerEndpoints(file string) (map[peerEndpoint]bool, error) {
	if file == "" {
		return nil, nil
	}
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	status, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !status.Mode().IsRegular() || status.Size() > 64<<10 {
		return nil, errors.New("节点连接许可文件格式或大小无效")
	}
	var local struct {
		Targets []peerEndpoint `json:"targets"`
	}
	d := json.NewDecoder(io.LimitReader(f, (64<<10)+1))
	d.DisallowUnknownFields()
	if d.Decode(&local) != nil || d.Decode(new(any)) != io.EOF || len(local.Targets) > 128 {
		return nil, errors.New("节点连接许可文件无效")
	}
	targets := make(map[peerEndpoint]bool, len(local.Targets))
	for _, target := range local.Targets {
		address, err := netip.ParseAddr(target.Address)
		if err != nil || address.Zone() != "" || address.IsMulticast() || address.IsUnspecified() ||
			!agentproto.ValidPeerProbeTarget(target.Node) || target.Port < 1 || target.Port > 65535 {
			return nil, errors.New("节点连接许可必须指定登记编号、IP 和端口")
		}
		target.Address = address.Unmap().String()
		if targets[target] {
			return nil, errors.New("节点连接许可存在重复")
		}
		targets[target] = true
	}
	return targets, nil
}

func (a *agent) servePeerProbe(ctx context.Context) error {
	readCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	response, err := a.Request(readCtx, http.MethodPost, agentproto.PeerProbeClaimPath, "", nil)
	if err != nil {
		var status *transport.ResponseError
		if errors.As(err, &status) && status.Code == http.StatusNotFound {
			return nil
		}
		return err
	}
	var payload struct {
		Work *agentproto.PeerProbeWork `json:"work"`
	}
	decoder := json.NewDecoder(io.LimitReader(response.Body, 8<<10))
	decoder.DisallowUnknownFields()
	err = decoder.Decode(&payload)
	response.Body.Close()
	if err != nil {
		return errors.New("节点连接任务格式无效")
	}
	item := payload.Work
	if item == nil {
		return nil
	}
	if !transport.SafeComponent(item.ID, 128) || len(item.Lease) != 64 || !agentproto.ValidPeerProbeTarget(item.TargetNode) {
		return errors.New("节点连接任务编号无效")
	}
	state := "refused"
	if address, err := netip.ParseAddr(item.Address); err == nil && address.Zone() == "" && item.TargetNode != a.Opts.NodeID {
		target := peerEndpoint{item.TargetNode, address.Unmap().String(), item.Port}
		if a.peerEndpoints[target] {
			state = "unreachable"
			dialer := net.Dialer{Timeout: 1500 * time.Millisecond}
			conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(target.Address, strconv.Itoa(target.Port)))
			if err == nil {
				state = "reachable"
				_ = conn.Close()
			}
		}
	}
	data, err := json.Marshal(agentproto.PeerProbeResult{Lease: item.Lease, Status: state})
	if err != nil {
		return err
	}
	reportCtx, stop := context.WithTimeout(ctx, 4*time.Second)
	defer stop()
	response, err = a.Request(reportCtx, http.MethodPost, agentproto.PeerProbeResultPath+item.ID, "", bytes.NewReader(data))
	if err != nil {
		return err
	}
	return response.Body.Close()
}
