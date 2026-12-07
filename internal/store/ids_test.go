package store

import (
	"testing"
	"time"
)

func TestIDsMonotonicWhenClockStepsBack(t *testing.T) {
	clock := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	steps := []time.Duration{0, 0, time.Millisecond, -time.Hour, 0, 2 * time.Millisecond}
	i := 0
	ids := newIDSource(func() time.Time {
		c := clock.Add(steps[i%len(steps)])
		i++
		return c
	})
	prev := ""
	for range 200 { // range over an int (Go 1.22+)
		id, err := ids.next()
		if err != nil {
			t.Fatal(err)
		}
		if id <= prev {
			t.Fatalf("id %s not greater than previous %s", id, prev)
		}
		prev = id
	}
}
