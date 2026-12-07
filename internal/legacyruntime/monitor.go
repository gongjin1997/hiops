package legacyruntime

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

type MonitorStats struct {
	HistoryCount        int           `json:"historyCount"`
	HistorySuccessCount int           `json:"historySuccessCount"`
	TodayCount          int           `json:"todayCount"`
	SuccessCount        int           `json:"successCount"`
	SevenDayChart       orderedCounts `json:"sevenDayChartPara"`
	OneYearChart        orderedCounts `json:"oneYearChartPara"`
}

// orderedCounts retains the order of Java's LinkedHashMap for clients
// that iterate through the chart object keys without sorting them.
type orderedCounts struct {
	keys   []string
	counts map[string]int
}

func newOrderedCounts() orderedCounts {
	return orderedCounts{counts: make(map[string]int)}
}

func (c *orderedCounts) add(day string, increment int) {
	if _, have := c.counts[day]; !have {
		c.keys = append(c.keys, day)
	}
	c.counts[day] += increment
}

func (c orderedCounts) MarshalJSON() ([]byte, error) {
	out := []byte{'{'}
	for i, key := range c.keys {
		if i > 0 {
			out = append(out, ',')
		}
		encoded, err := json.Marshal(key)
		if err != nil {
			return nil, err
		}
		out = append(out, encoded...)
		out = append(out, ':')
		out = strconv.AppendInt(out, int64(c.counts[key]), 10)
	}
	return append(out, '}'), nil
}

func countMonitor(today time.Time, samples []RequestMonitor) *MonitorStats {
	year, month, day := today.Date()
	today = time.Date(year, month, day, 0, 0, 0, 0, today.Location())
	monthStart := time.Date(year, month, 1, 0, 0, 0, 0, today.Location())
	weekBoundary, yearBoundary := today.AddDate(0, 0, -7), monthStart.AddDate(-1, 0, 0)
	stats := MonitorStats{
		HistoryCount: len(samples), SevenDayChart: newOrderedCounts(), OneYearChart: newOrderedCounts(),
	}
	const layout = "20060102"
	for offset := 0; offset < 7; offset++ {
		stats.SevenDayChart.add(today.AddDate(0, 0, -offset).Format(layout), 0)
	}
	for offset := 0; offset < 12; offset++ {
		stats.OneYearChart.add(monthStart.AddDate(0, -offset, 0).Format(layout), 0)
	}
	todayKey := today.Format(layout)
	for _, sample := range samples {
		if sample.CreateDate == nil {
			return nil
		}
		date, ok := monitorDay(*sample.CreateDate, today.Location())
		if !ok {
			return nil
		}
		success := sample.Status != nil && *sample.Status == "success"
		if success {
			stats.HistorySuccessCount++
		}
		if strings.Contains(todayKey, *sample.CreateDate) {
			stats.TodayCount++
			if success {
				stats.SuccessCount++
			}
		}
		if date.After(weekBoundary) {
			stats.SevenDayChart.add(date.Format(layout), 1)
		}
		if date.After(yearBoundary) {
			start := time.Date(date.Year(), date.Month(), 1, 0, 0, 0, 0, date.Location())
			stats.OneYearChart.add(start.Format(layout), 1)
		}
	}
	return &stats
}

// Adjacent year/month tokens take four and two characters. The last day token
// accepts a signed integer prefix. This preserves the published numeric and
// ISO-like fixture forms, including lenient month/day overflow.
func monitorDay(text string, zone *time.Location) (time.Time, bool) {
	if len(text) < 7 {
		return time.Time{}, false
	}
	year, errYear := strconv.ParseInt(text[:4], 10, 32)
	month, errMonth := strconv.ParseInt(text[4:6], 10, 32)
	rest := text[6:]
	start := 0
	if rest[0] == '-' {
		start = 1
	}
	end := start
	for end < len(rest) && rest[end] >= '0' && rest[end] <= '9' {
		end++
	}
	if errYear != nil || errMonth != nil || start == end {
		return time.Time{}, false
	}
	day, err := strconv.ParseInt(rest[:end], 10, 32)
	if err != nil {
		return time.Time{}, false
	}
	return time.Date(int(year), time.Month(month), int(day), 0, 0, 0, 0, zone), true
}
