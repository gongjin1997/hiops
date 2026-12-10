package deploy

import (
	"context"
	"database/sql"

	"hiops/internal/deploy/contract"
)

type (
	IACNode        = contract.IACNode
	IACAgentBatch  = contract.IACAgentBatch
	IACFileHandoff = contract.IACFileHandoff
)

type IACAgentOperations struct {
	Authorize    func(context.Context, *sql.Tx, string) (bool, error)
	Files        IACFileRegistry
	ModelFiles   ModelFileTransport
	ModelScripts ModelScriptTransport
	Scripts      IACScriptRegistry
	Nodes        func(context.Context, *sql.Tx, string, string, string, []string) (map[string]IACNode, error)
	SaltNodes    func(context.Context, *sql.Tx, string, string, string, []string) (map[string]IACNode, error)
}
