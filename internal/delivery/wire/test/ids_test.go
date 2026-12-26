package wire_test

import (
	"strconv"
	"sync"
	"testing"
	"time"

	"hiops/internal/delivery/wire"
)

func TestNumberSequenceWithClockRollbackAndRollover(t *testing.T) {
	const start = int64(1790000000000)
	g := wire.NewSnowflakeForTest(77 << 12)
	last := int64(-1)
	for i := 0; i < 10000; i++ {
		wall := start
		if i > 5 {
			wall -= 30000
		}
		n, err := g.NextAtForTest(wall)
		id, e := strconv.ParseInt(n, 10, 64)
		if err != nil || e != nil || id <= last || id>>12&1023 != 77 {
			t.Fatal(i, n, err, e)
		}
		last = id
	}
	if g.LastMillisForTest() != start+2 {
		t.Fatal(g.LastMillisForTest())
	}
	const workers = 12
	ids := make(chan string, workers*500)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 500 {
				value, _ := g.NextAtForTest(start + 1)
				ids <- value
			}
		}()
	}
	wg.Wait()
	close(ids)
	seen := map[string]bool{}
	for v := range ids {
		if seen[v] {
			t.Fatal("collision", v)
		}
		seen[v] = true
	}
}

func TestModelTimestampsRemainOrderedAcrossClockCorrections(t *testing.T) {
	c := &wire.ModelClock{}
	start := time.Unix(1790000000, 0)
	for _, entry := range []struct{ elapsed, wall, want time.Duration }{
		{0, 0, 0}, {time.Second, -time.Minute, time.Second}, {2 * time.Second, -59 * time.Second, 2 * time.Second}, {3 * time.Second, time.Hour, time.Hour}, {4 * time.Second, 0, time.Hour + time.Second},
	} {
		got := c.ObserveForTest(start.Add(entry.elapsed), start.Add(entry.wall))
		if !got.Equal(start.Add(entry.want)) {
			t.Fatalf("%v: got %s", entry, got)
		}
	}
}
