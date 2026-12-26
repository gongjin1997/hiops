package flow

import "time"



func (f *FlowTemplateSpec) NormalizeForTest() error               { return f.normalize() }
func (c ScheduleCalendar) NextAfterForTest(t time.Time) time.Time { return c.nextAfter(t) }
func (c ScheduleCalendar) DueForTest(next, now time.Time, policy string) ScheduleDue {
	return c.due(next, now, policy)
}
