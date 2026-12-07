package legacyappmodel

import (
	"context"
	"database/sql"
)

type IACNode struct{ Address, Binding string }

type IACAgentBatch struct {
	ID, Environment, App, Actor string
	Timeout                     int
	Hosts                       []string
	Nodes                       map[string]IACNode
}

type IACFileHandoff struct {
	IACAgentBatch
	Target, User, SHA256 string
	Mode                 uint32
}

type IACAgentOperations struct {
	Authorize    func(context.Context, *sql.Tx, string) (bool, error)
	Files        IACFileRegistry
	ModelFiles   ModelFileTransport
	ModelScripts ModelScriptTransport
	SendAPIRules SendAPIRegistry
	Scripts      IACScriptRegistry
	Nodes        func(context.Context, *sql.Tx, string, string, string, []string) (map[string]IACNode, error)
	SaltNodes    func(context.Context, *sql.Tx, string, string, string, []string) (map[string]IACNode, error)
}
