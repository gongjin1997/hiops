// Package legacymodel holds the shared wire and identifier conventions of ops-model.
package wire

import (
	"net"
	"os"
	"strconv"
	"sync"
	"time"
)

type snowflake struct {
	sync.Mutex
	lastMillis, sequence, workerBits int64
}

var ids = snowflake{lastMillis: -1, workerBits: legacyWorkerBits()}

func legacyWorkerBits() int64 {
	var datacenter int64
	interfaces, _ := net.Interfaces()
	for _, iface := range interfaces {
		mac := iface.HardwareAddr
		if len(mac) < 2 || iface.Flags&net.FlagUp == 0 {
			continue
		}
		datacenter = (int64(mac[len(mac)-2])<<8 | int64(mac[len(mac)-1])) >> 6 & 31
		break
	}
	var worker int64
	for _, ch := range strconv.FormatInt(datacenter, 10) + strconv.Itoa(os.Getpid()) {
		worker = (worker*31 + int64(ch)) & 31
	}
	return datacenter<<17 | worker<<12
}

// CurrentTime advances by elapsed monotonic time across a backward clock
// correction. Forward corrections update the wall-clock anchor immediately.
type modelClock struct {
	sync.Mutex
	anchor time.Time
	wall   time.Time
}

var releaseClock modelClock

func (c *modelClock) observe(elapsed, wall time.Time) time.Time {
	if c.anchor.IsZero() {
		c.anchor, c.wall = elapsed, wall
		return wall
	}
	projected := c.wall.Add(elapsed.Sub(c.anchor))
	if wall.After(projected) {
		c.anchor, c.wall = elapsed, wall
		return wall
	}
	return projected
}

func CurrentTime() time.Time {
	releaseClock.Lock()
	defer releaseClock.Unlock()
	now := time.Now()
	return releaseClock.observe(now, now.Round(0))
}

func (s *snowflake) nextAt(millis int64) (string, error) {
	s.Lock()
	defer s.Unlock()
	if millis <= s.lastMillis {
		millis = s.lastMillis
		s.sequence++
		if s.sequence > 4095 {
			millis++
			s.sequence = 0
		}
	} else {
		s.sequence = 0
	}
	s.lastMillis = millis
	return strconv.FormatInt((millis-1680278400000)<<22|s.workerBits|s.sequence, 10), nil
}

type Snowflake = snowflake

func NewSnowflakeForTest(workerBits int64) *Snowflake {
	return &snowflake{lastMillis: -1, workerBits: workerBits}
}

func (s *snowflake) NextAtForTest(millis int64) (string, error) { return s.nextAt(millis) }
func (s *snowflake) LastMillisForTest() int64                   { return s.lastMillis }

type ModelClock = modelClock

func (c *modelClock) ObserveForTest(elapsed, wall time.Time) time.Time {
	return c.observe(elapsed, wall)
}

func NewID() (string, error) { return ids.nextAt(CurrentTime().UnixMilli()) }
