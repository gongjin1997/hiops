package node

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"hiops/internal/agentproto"
	"hiops/internal/cmdb/collect"
)

func (s *Service) recordReleaseAgentInventory(w http.ResponseWriter, r *http.Request) {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	var snapshot agentproto.InventorySnapshot
	if decoder.Decode(&snapshot) != nil || decoder.Decode(new(any)) != io.EOF {
		fail(w, http.StatusBadRequest, "节点资产数据无效")
		return
	}
	ctx := r.Context()
	tx, agent, err := s.releaseAgentTransaction(ctx, r)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	defer tx.Rollback()
	var name, address string
	if err := tx.QueryRowContext(ctx, "SELECT name,coalesce(address,'') FROM node_agents WHERE id=$1 AND project_id=$2", agent.ID, agent.Project).Scan(&name, &address); err != nil {
		respondReleaseError(w, err)
		return
	}
	if err := touchReleaseAgent(ctx, tx, agent); err != nil {
		respondReleaseError(w, err)
		return
	}
	err = s.storeEnvironmentInventory(ctx, agent, name, address, snapshot)
	if err == nil {
		err = tx.Commit()
	}
	if errors.Is(err, collect.ErrInvalidInventory) {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"accepted": true})
}

func (s *Service) storeEnvironmentInventory(ctx context.Context, agent releaseAgentIdentity, name, address string, snapshot agentproto.InventorySnapshot) error {
	app := agent.Project
	if agent.Project == s.legacyProject() {
		app = s.legacyAppID()
	}
	scopedDB, err := s.OpenScopedDB(ctx, agent.Project)
	if err != nil {
		return err
	}
	tx, err := scopedDB.BeginTx(ctx, &sql.TxOptions{})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := collect.RecordNodeInventory(ctx, tx, app, agent.ID, name, address, snapshot); err != nil {
		return err
	}
	if err := collect.ProjectNodeInventory(ctx, tx, agent.Project, app, agent.ID, name, address, snapshot); err != nil {
		return err
	}
	return tx.Commit()
}
