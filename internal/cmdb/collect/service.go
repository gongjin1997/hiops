package collect

import (
	"context"
	"database/sql"
	"net/http"

	"hiops/internal/cmdb/catalog"
)

const NodeAssetInventory = nodeAssetInventory

type Service = service

type TransferredAssetBatch struct {
	Destination   string
	TargetProject string
	App           string
	Hosts         []catalog.Doc
}

type HostTransferTarget func(context.Context, *http.Request, string, func(*sql.Tx, string, string) error) error

type service struct {
	DB             *sql.DB
	TransferTarget HostTransferTarget
	ProvisionAgent HostAgentProvision
	EnrollAgent    HostAgentEnrollment
	SaltScanner    HostSaltScanner
}
