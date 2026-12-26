package provision


func NewSupervisorForTest(opts SupervisorOptions) *Supervisor {
	return &Supervisor{opts: opts}
}

func (s *Supervisor) DoneForTest() <-chan struct{} { return s.done }
