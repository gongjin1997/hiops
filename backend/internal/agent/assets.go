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
	snapshot.ManagedFiles = a.sw.LocalManagedFiles()
	body, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	reportCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	response, err := a.Request(reportCtx, http.MethodPost, agentproto.InventoryPath, "", bytes.NewReader(body))
	if err != nil {
		return err
	}
	return response.Body.Close()
}
