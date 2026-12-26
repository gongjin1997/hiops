package engineering

const (
	// KindEngineeringRun is the unified scheduler kind for advancing engineering runs.
	KindEngineeringRun = "engineering.run"
	// KindEngineeringCheck is the unified scheduler kind for running engineering service checks
	// (startup & test stages) without blocking the engineering queue or falling into reconcile.
	KindEngineeringCheck = "engineering.check"
)
