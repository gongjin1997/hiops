package gateway

import (
	"encoding/json"
	"strconv"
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

func newMonitorStats(today time.Time) *MonitorStats {
	year, month, day := today.Date()
	today = time.Date(year, month, day, 0, 0, 0, 0, today.Location())
	monthStart := time.Date(year, month, 1, 0, 0, 0, 0, today.Location())

	stats := MonitorStats{
		SevenDayChart: newOrderedCounts(), OneYearChart: newOrderedCounts(),
	}
	const layout = "20060102"
	for offset := 0; offset < 7; offset++ {
		stats.SevenDayChart.add(today.AddDate(0, 0, -offset).Format(layout), 0)
	}
	for offset := 0; offset < 12; offset++ {
		stats.OneYearChart.add(monthStart.AddDate(0, -offset, 0).Format(layout), 0)
	}
	return &stats
}
