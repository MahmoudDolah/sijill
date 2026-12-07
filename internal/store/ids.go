package store

import (
	"crypto/rand"
	"sync"
	"time"

	"github.com/oklog/ulid/v2"
)

// idSource issues ULIDs that are strictly increasing within one process
// (SPEC §3.3), even if the clock steps backwards.
type idSource struct {
	mu      sync.Mutex
	now     func() time.Time
	entropy *ulid.MonotonicEntropy
	lastMS  uint64
}

func newIDSource(now func() time.Time) *idSource {
	// MonotonicEntropy increments the random part when two ids share a
	// millisecond, so ids generated in the same ms still sort in order.
	return &idSource{now: now, entropy: ulid.Monotonic(rand.Reader, 0)}
}

func (s *idSource) next() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ms := ulid.Timestamp(s.now())
	if ms < s.lastMS {
		ms = s.lastMS // clock went backwards: stay on the last ms so order holds
	}
	s.lastMS = ms
	id, err := ulid.New(ms, s.entropy)
	if err != nil {
		return "", err
	}
	return id.String(), nil
}
