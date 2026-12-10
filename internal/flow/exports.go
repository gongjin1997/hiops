package flow

import "time"

const ScheduleLocalLayout = scheduleLocalLayout

type (
	FlowNode           = flowNode
	FlowSpec           = flowSpec
	ScheduleInput      = scheduleInput
	ScheduleBinding    = scheduleBinding
	ScheduleOccurrence = scheduleOccurrence
	ScheduleDue        = scheduleDue
)

func (f *FlowSpec) Normalize() error                       { return f.normalize() }
func (c ScheduleCalendar) NextAfter(t time.Time) time.Time { return c.nextAfter(t) }
func (c ScheduleCalendar) Due(next, now time.Time, policy string) ScheduleDue {
	return c.due(next, now, policy)
}
func (d ScheduleDue) Eligible() time.Time       { return d.eligible }
func (d ScheduleDue) SkippedThrough() time.Time { return d.skippedThrough }
func (d ScheduleDue) Next() time.Time           { return d.next }
