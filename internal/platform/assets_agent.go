package platform

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"liveops/internal/legacycmdb"
	"liveops/internal/nodeinventory"
)

func (s *Server) recordReleaseAgentInventory(w http.ResponseWriter, r *http.Request) {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	var snapshot nodeinventory.Snapshot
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
	if err := tx.QueryRowContext(ctx, "SELECT name,coalesce(address,'') FROM nodes WHERE id=$1 AND project_id=$2", agent.ID, agent.Project).Scan(&name, &address); err != nil {
		respondReleaseError(w, err)
		return
	}
	if err := touchReleaseAgent(ctx, tx, agent); err != nil {
		respondReleaseError(w, err)
		return
	}
	if agent.Project == s.legacyProject() {
		err = legacycmdb.RecordNodeInventory(ctx, tx, s.legacyAppID(), agent.ID, name, address, snapshot)
		if err == nil {
			err = legacycmdb.ProjectNodeInventory(ctx, tx, agent.Project, s.legacyAppID(), agent.ID, name, address, snapshot)
		}
	} else {
		err = s.storeAdditionalEnvironmentInventory(ctx, agent, name, address, snapshot)
	}
	if err == nil {
		err = tx.Commit()
	}
	if errors.Is(err, legacycmdb.ErrInvalidInventory) {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"accepted": true})
}

func (s *Server) storeAdditionalEnvironmentInventory(ctx context.Context, agent releaseAgentIdentity, name, address string, snapshot nodeinventory.Snapshot) error {
	scope, err := s.legacyEnvironment(ctx, agent.Project)
	if err != nil {
		return err
	}
	tx, err := scope.db.BeginTx(ctx, &sql.TxOptions{})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := legacycmdb.RecordNodeInventory(ctx, tx, agent.Project, agent.ID, name, address, snapshot); err != nil {
		return err
	}
	if err := legacycmdb.ProjectNodeInventory(ctx, tx, agent.Project, agent.Project, agent.ID, name, address, snapshot); err != nil {
		return err
	}
	return tx.Commit()
}
