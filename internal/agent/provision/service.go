package provision

type Supervisor = agentSupervisor

func NewSupervisorForTest(opts SupervisorOptions) *Supervisor {
	return &agentSupervisor{opts: opts}
}

func (s *Supervisor) DoneForTest() <-chan struct{} { return s.done }
