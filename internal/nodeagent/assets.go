package nodeagent

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"time"

	"liveops/internal/nodeinventory"
)

func (a *agent) reportLocalAssets(ctx context.Context) error {
	snapshot, err := nodeinventory.Local()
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
	response, err := a.request(reportCtx, http.MethodPost, "/liveops/api/v1/agent/inventory", "", bytes.NewReader(body))
	if err != nil {
		return err
	}
	return response.Body.Close()
}
