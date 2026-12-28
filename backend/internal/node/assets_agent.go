package node

import (
	"errors"
	"net/http"

	"hiops/internal/agentproto"
	"hiops/internal/cmdb/host"
	"hiops/internal/httpx"
	"hiops/internal/release"
	"hiops/internal/store"
)

// RecordReleaseAgentInventory 收下节点上报的主机情况，存在平台库里，再归到对应的主机资产上。
func (s *Service) RecordReleaseAgentInventory(w http.ResponseWriter, r *http.Request) {
	var snapshot agentproto.InventorySnapshot
	if httpx.StrictJSON(http.MaxBytesReader(w, r.Body, 1<<20), &snapshot) != nil {
		httpx.Fail(w, http.StatusBadRequest, host.ErrInvalidReport.Error())
		return
	}
	ctx := r.Context()
	tx, agent, err := s.Release.ReleaseAgentTransaction(ctx, r)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer tx.Rollback()
	if err = release.TouchReleaseAgent(ctx, tx, agent); err == nil {
		err = store.WithEnvironmentTablesIfScoped(ctx, tx, agent.Project, func() error { return host.Report(ctx, tx, agent.Project, agent.ID, snapshot) })
	}
	if err == nil {
		err = tx.Commit()
	}
	if errors.Is(err, host.ErrInvalidReport) {
		httpx.Fail(w, http.StatusBadRequest, host.ErrInvalidReport.Error())
		return
	}
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]bool{"accepted": true})
}
