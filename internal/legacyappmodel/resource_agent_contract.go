package legacyappmodel

import "context"

// ResourceAgentWork records a fixed lifecycle action on a verified cloud node.
type ResourceAgentWork struct {
	AppID, Actor, OrderID, TaskID string
	InstanceID, HostName, Address string
	ExpectedNodeID                string
	Attempt                       int
	Action                        string
}

// ResourceAgentReceipt contains only authenticated observations from the native lifecycle queue.
type ResourceAgentReceipt struct {
	NodeID, WorkID, Status, State string
	HostName, Address             string
}

type ResourceAgentOperation func(context.Context, ResourceAgentWork) (ResourceAgentReceipt, error)
