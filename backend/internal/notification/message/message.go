// Package message renders the versioned allowlist captured by the notification outbox.
package message

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type Identity struct {
	DeliveryID   string `json:"deliveryId"`
	Environment  string `json:"environment"`
	Purpose      string `json:"purpose"`
	SourceID     string `json:"sourceId"`
	Event        string `json:"event"`
	EventVersion string `json:"eventVersion"`
}

type Check struct {
	ID                  string `json:"id"`
	Name                string `json:"name"`
	Type                string `json:"type"`
	Executor            string `json:"executor"`
	ConsecutiveFailures int    `json:"consecutiveFailures"`
	AlertAfterFailures  int    `json:"alertAfterFailures"`
	LastRun             struct {
		Passed int `json:"passed"`
		Total  int `json:"total"`
	} `json:"lastRun"`
	StartedAt   time.Time  `json:"startedAt"`
	RecoveredAt *time.Time `json:"recoveredAt"`
}

type Task struct {
	ScheduleID string `json:"scheduleId"`
	Name       string `json:"name"`
	Workflow   struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Revision int    `json:"revision"`
	} `json:"workflow"`
	RunID       string     `json:"runId"`
	Trigger     string     `json:"trigger"`
	ScheduledAt *time.Time `json:"scheduledAt"`
	StartedAt   time.Time  `json:"startedAt"`
	EndedAt     time.Time  `json:"endedAt"`
	Steps       struct {
		Total     int `json:"total"`
		Succeeded int `json:"succeeded"`
		Failed    int `json:"failed"`
		Skipped   int `json:"skipped"`
		NotRun    int `json:"notRun"`
	} `json:"steps"`
	FailedSteps []string `json:"failedSteps"`
}

type Envelope struct {
	Identity
	Message         string    `json:"message,omitempty"`
	EnvironmentName string    `json:"environmentName"`
	Site            string    `json:"site"`
	OccurredAt      time.Time `json:"occurredAt"`
	TimeZone        string    `json:"timeZone"`
	Title           string    `json:"title"`
	Text            string    `json:"text"`
	Link            string    `json:"link,omitempty"`
	Check           *Check    `json:"check,omitempty"`
	Task            *Task     `json:"task,omitempty"`
}

const TestMessage = "这是一条通知渠道测试消息"
const maxText = 2000

var errSnapshot = errors.New("通知快照无效，未发送")

// Keep each name on one line, even if it came from earlier application versions.
func name(s string, limit int) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) || unicode.Is(unicode.Bidi_Control, r) {
			return ' '
		}
		return r
	}, s))
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	return string([]rune(s)[:limit-1]) + "…"
}

func detailURL(base string, id Identity, task *Task) string {
	if base == "" || id.Purpose == "test" {
		return ""
	}
	u, err := url.Parse(strings.TrimSpace(base))
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" || strings.Contains(u.Host, "\\") {
		return ""
	}
	prefix := strings.TrimRight(u.String(), "/") + "/console/env/" + url.PathEscape(id.Environment)
	if task != nil {
		return prefix + "/release/workflows/runs/" + url.PathEscape(task.RunID)
	}
	return prefix + "/monitor/checks?check=" + url.QueryEscape(id.SourceID)
}

// Render decodes only the projected fields. Neither settings nor mutable
// source records are read when dispatching or retrying a delivery.
func Render(id Identity, snapshot []byte) (Envelope, error) {
	var src struct {
		EnvironmentName, Site, TimeZone, Channel, Base string
		OccurredAt                                     time.Time
		Check                                          *Check
		Task                                           *Task
	}
	if json.Unmarshal(snapshot, &src) != nil || src.OccurredAt.IsZero() || src.TimeZone == "" || src.TimeZone == "Local" {
		return Envelope{}, errSnapshot
	}
	loc, err := time.LoadLocation(src.TimeZone)
	if err != nil {
		return Envelope{}, errSnapshot
	}
	local := func(t time.Time) time.Time { return t.In(loc).Truncate(time.Second) }
	m := Envelope{Identity: id, EnvironmentName: name(src.EnvironmentName, 64), Site: name(src.Site, 64), TimeZone: src.TimeZone, OccurredAt: local(src.OccurredAt)}
	switch id.Purpose {
	case "test":
		if id.Event != "test" || src.Channel == "" {
			return Envelope{}, errSnapshot
		}
		m.Message = TestMessage
	case "alert":
		c := src.Check
		if c == nil || c.ID != id.SourceID || c.StartedAt.IsZero() || c.Name == "" || checkTypes[c.Type] == "" || executors[c.Executor] == "" || (id.Event != "triggered" && id.Event != "recovered") || (id.Event == "recovered") != (c.RecoveredAt != nil) {
			return Envelope{}, errSnapshot
		}
		c.Name = name(c.Name, 64)
		c.StartedAt = local(c.StartedAt)
		if c.RecoveredAt != nil {
			*c.RecoveredAt = local(*c.RecoveredAt)
		}
		m.Check = c
	case "task":
		r := src.Task
		if r == nil || r.ScheduleID != id.SourceID || r.RunID == "" || r.StartedAt.IsZero() || r.EndedAt.IsZero() || r.Name == "" || r.Workflow.Name == "" || r.Trigger != "scheduled" && r.Trigger != "manual" || (r.Trigger == "scheduled") != (r.ScheduledAt != nil) || id.Event != "succeeded" && id.Event != "failed" {
			return Envelope{}, errSnapshot
		}
		r.Name = name(r.Name, 64)
		r.Workflow.Name = name(r.Workflow.Name, 64)
		r.StartedAt, r.EndedAt = local(r.StartedAt), local(r.EndedAt)
		if r.ScheduledAt != nil {
			*r.ScheduledAt = local(*r.ScheduledAt)
		}
		for i, s := range r.FailedSteps {
			r.FailedSteps[i] = name(s, 64)
		}
		m.Task = r
	default:
		return Envelope{}, errSnapshot
	}
	m.Link = detailURL(src.Base, id, m.Task)
	for limit := 64; limit >= 1; limit-- {
		m.Title, m.Text = m.lines(src.Channel, limit)
		if len(m.Text) <= maxText {
			return m, nil
		}
	}
	return Envelope{}, errors.New("通知链接过长，无法生成完整正文")
}

var checkTypes = map[string]string{"http": "HTTP", "tcp": "TCP", "process": "进程", "script": "脚本"}
var executors = map[string]string{"platform": "平台发起", "node": "节点发起"}

func duration(start, end time.Time) string {
	seconds := max(int64(end.Sub(start)/time.Second), 0)
	if seconds < 60 {
		return fmt.Sprintf("%d 秒", seconds)
	}
	return fmt.Sprintf("%d 分 %d 秒", seconds/60, seconds%60)
}

func (m Envelope) lines(channel string, limit int) (string, string) {
	var lines []string
	title := "【" + m.EnvironmentName + "】"
	switch {
	case m.Check != nil:
		c := m.Check
		object := fmt.Sprintf("检查：%s（%s，%s）", name(c.Name, limit), checkTypes[c.Type], executors[c.Executor])
		start := "开始时间：" + c.StartedAt.Format(time.DateTime)
		if c.RecoveredAt != nil {
			lines = []string{title + "服务检查恢复", object, "情况：已恢复，告警持续 " + duration(c.StartedAt, *c.RecoveredAt), start, "恢复时间：" + c.RecoveredAt.Format(time.DateTime)}
		} else {
			lines = []string{title + "服务检查告警", object, fmt.Sprintf("情况：连续失败 %d 次，达到告警条件；最近一次 %d 项里 %d 项通过", c.ConsecutiveFailures, c.LastRun.Total, c.LastRun.Passed), start}
		}
	case m.Task != nil:
		t := m.Task
		trigger := "触发：手动"
		if t.ScheduledAt != nil {
			trigger = "触发：按计划，计划时间 " + t.ScheduledAt.Format("2006-01-02 15:04")
		}
		if m.Event == "failed" {
			title += "定时任务失败"
		} else {
			title += "定时任务成功"
		}
		lines = []string{title, fmt.Sprintf("任务：%s（编排：%s，第 %d 版）", name(t.Name, limit), name(t.Workflow.Name, limit), t.Workflow.Revision),
			trigger, fmt.Sprintf("用时：%s 开始，%s 结束，共 %s", t.StartedAt.Format(time.TimeOnly), t.EndedAt.Format(time.TimeOnly), duration(t.StartedAt, t.EndedAt)),
			"步骤：" + t.stepLine(limit)}
		if m.Event == "failed" {
			lines = append(lines, "失败原因请在平台查看。")
		}
	default:
		lines = []string{"【Hand Infra OPS】通知渠道测试", "渠道：" + name(channel, limit), "发送时间：" + m.OccurredAt.Format(time.DateTime), "收到这条消息说明渠道可用，不需要回复。"}
	}
	if m.Link != "" {
		lines = append(lines, "查看："+m.Link)
	}
	footer := "来自 Hand Infra OPS"
	if m.Site != "" {
		footer += " · " + m.Site
	}
	return lines[0], strings.Join(append(lines, footer), "\n")
}

func (t Task) stepLine(limit int) string {
	s := t.Steps
	if s.Total == s.Succeeded {
		return fmt.Sprintf("%d 步全部成功", s.Total)
	}
	var parts []string
	if s.Succeeded > 0 {
		parts = append(parts, fmt.Sprintf("%d 步成功", s.Succeeded))
	}
	if s.Failed > 0 {
		var labels []string
		for _, v := range t.FailedSteps[:min(len(t.FailedSteps), 3)] {
			labels = append(labels, name(v, limit))
		}
		names := strings.Join(labels, "、")
		if s.Failed > 3 {
			names += fmt.Sprintf("等 %d 个", s.Failed)
		}
		parts = append(parts, fmt.Sprintf("%d 步失败（%s）", s.Failed, names))
	}
	if s.Skipped > 0 {
		parts = append(parts, fmt.Sprintf("%d 步跳过", s.Skipped))
	}
	if s.NotRun > 0 {
		parts = append(parts, fmt.Sprintf("%d 步未执行", s.NotRun))
	}
	return fmt.Sprintf("%d 步中 %s", s.Total, strings.Join(parts, "，"))
}
