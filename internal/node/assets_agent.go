package node

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"hiops/internal/agentproto"
	"hiops/internal/cmdb/collect"
	"hiops/internal/cmdb/host"
	"hiops/internal/httpx"
	"hiops/internal/release"
)

func (s *Service) RecordReleaseAgentInventory(w http.ResponseWriter, r *http.Request) {
	var snapshot agentproto.InventorySnapshot
	if httpx.StrictJSON(http.MaxBytesReader(w, r.Body, 1<<20), &snapshot) != nil {
		httpx.Fail(w, http.StatusBadRequest, collect.InvalidInventoryMessage)
		return
	}
	ctx := r.Context()
	tx, agent, err := s.Release.ReleaseAgentTransaction(ctx, r)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer tx.Rollback()
	machine := host.NodeMachine{ID: agent.ID, Environment: agent.Environment}
	var retired bool
	if err := tx.QueryRowContext(ctx, "SELECT name,coalesce(address,''),retired_at IS NOT NULL FROM node_agents WHERE id=$1 AND project_id=$2", agent.ID, agent.Project).
		Scan(&machine.Name, &machine.Address, &retired); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	if err := release.TouchReleaseAgent(ctx, tx, agent); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	err = s.storeEnvironmentInventory(ctx, agent.Project, machine, retired, snapshot)
	if err == nil {
		err = tx.Commit()
	}
	if errors.Is(err, collect.ErrInvalidInventory) {
		httpx.Fail(w, http.StatusBadRequest, collect.InvalidInventoryMessage)
		return
	}
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]bool{"accepted": true})
}

func (s *Service) storeEnvironmentInventory(ctx context.Context, project string, machine host.NodeMachine, retired bool, snapshot agentproto.InventorySnapshot) error {
	app := project
	if project == s.LegacyProject() {
		app = s.LegacyAppID()
	}
	scopedDB, err := s.OpenScopedDB(ctx, project)
	if err != nil {
		return err
	}
	tx, err := scopedDB.BeginTx(ctx, &sql.TxOptions{})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := collect.RecordNodeInventory(ctx, tx, app, machine.ID, machine.Name, machine.Address, snapshot); err != nil {
		return err
	}
	apply := func() (bool, error) {
		return collect.ProjectNodeInventory(ctx, tx, project, app, machine.ID, machine.Name, machine.Address, snapshot)
	}
	found, err := apply()
	if err != nil {
		return err
	}
	// Deleting or retiring a host retires its node (D59). The agent may still
	// report, but it must not bring the host back.
	if !found && !retired {
		created, err := host.RegisterReportingNodeTx(ctx, tx, project, app, machine)
		if err != nil {
			return err
		}
		if created {
			if _, err = apply(); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}
