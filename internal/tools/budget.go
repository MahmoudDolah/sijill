package tools

import (
	"errors"
	"sync"
	"time"
)

// Budget enforces per-turn limits (SPEC §6.8). Adapters that run a tool
// loop create one per user turn and pass it to every Call of that turn.
type Budget interface {
	// Begin is called before a tool runs. A non-nil error makes the call
	// return budget_exhausted without running.
	Begin() error
	// End charges a finished call: the size of its JSON result and its time.
	End(resultBytes int, elapsed time.Duration)
	// Remaining is reported by memory_describe.
	Remaining() Remaining
}

// Remaining is the budget left in a turn (tools.schema.json#/$defs/budget).
type Remaining struct {
	CallsRemaining        int     `json:"calls_remaining"`
	ResultTokensRemaining int     `json:"result_tokens_remaining"`
	SecondsRemaining      float64 `json:"seconds_remaining"`
}

// Limits are per-turn limits.
type Limits struct {
	Calls        int
	ResultTokens int // estimated as bytes/4
	Wall         time.Duration
}

// DefaultLimits returns the SPEC §6.8 defaults.
func DefaultLimits() Limits {
	return Limits{Calls: 8, ResultTokens: 12000, Wall: 10 * time.Second}
}

// TurnBudget is the reference Budget. It is safe for concurrent use.
type TurnBudget struct {
	mu     sync.Mutex
	limits Limits
	calls  int
	tokens int
	wall   time.Duration
}

// NewTurnBudget returns a fresh budget for one user turn.
func NewTurnBudget(l Limits) *TurnBudget { return &TurnBudget{limits: l} }

// resultTokens estimates a result's tokens as bytes/4, rounded up (§6.8).
func resultTokens(bytes int) int { return (bytes + 3) / 4 }

var errExhausted = errors.New("memory budget for this turn is used up")

// Begin implements Budget.
func (b *TurnBudget) Begin() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	exhausted := b.calls >= b.limits.Calls || b.tokens >= b.limits.ResultTokens || b.wall >= b.limits.Wall
	b.calls++ // a refused call still counts as begun (SPEC §8.1.6 rule 6)
	if exhausted {
		return errExhausted
	}
	return nil
}

// End implements Budget.
func (b *TurnBudget) End(resultBytes int, elapsed time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.tokens += resultTokens(resultBytes)
	b.wall += elapsed
}

// Used reports the calls begun, those refused with budget_exhausted
// included, and the result tokens charged so far.
func (b *TurnBudget) Used() (calls, resultTokens int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls, b.tokens
}

// Remaining implements Budget.
func (b *TurnBudget) Remaining() Remaining {
	b.mu.Lock()
	defer b.mu.Unlock()
	return Remaining{
		CallsRemaining:        max(0, b.limits.Calls-b.calls),
		ResultTokensRemaining: max(0, b.limits.ResultTokens-b.tokens),
		SecondsRemaining:      max(0, (b.limits.Wall - b.wall).Seconds()),
	}
}
