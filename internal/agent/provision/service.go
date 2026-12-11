package provision

type Supervisor = agentSupervisor

func NewSupervisor(opts SupervisorOptions) *Supervisor {
	return &agentSupervisor{opts: opts}
}

func (s *Supervisor) Done() <-chan struct{} { return s.done }
