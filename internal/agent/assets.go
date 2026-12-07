package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"time"

	"hiops/internal/agentproto"
)

func (a *agent) reportLocalAssets(ctx context.Context) error {
	snapshot, err := agentproto.CollectLocalInventory()
	if err != nil {
		return err
	}
	snapshot.ManagedFiles = a.localManagedFiles()
	body, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	reportCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	response, err := a.request(reportCtx, http.MethodPost, "/agent/v1/inventory", "", bytes.NewReader(body))
	if err != nil {
		return err
	}
	return response.Body.Close()
}
