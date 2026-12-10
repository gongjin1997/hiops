package gateway_test

import "hiops/internal/gateway"

const (
	Prefix                  = gateway.Prefix
	RouterPrefix            = gateway.RouterPrefix
	DispatchPrefix          = gateway.DispatchPrefix
	Schema                  = gateway.Schema
	ManageSchema            = gateway.ManageSchema
	DispatchSchema          = gateway.DispatchSchema
	RequestInfoSchema       = gateway.RequestInfoSchema
	UnifiedGatewayEnvSchema = gateway.UnifiedGatewayEnvSchema
)

var (
	Register         = gateway.Register
	RegisterDispatch = gateway.RegisterDispatch
)

type (
	Options        = gateway.Options
	Store          = gateway.Store
	LimitConfig    = gateway.LimitConfig
	Router         = gateway.Router
	RequestData    = gateway.RequestData
	RequestMonitor = gateway.RequestMonitor
)
