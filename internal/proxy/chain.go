package proxy

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"sync"

	"github.com/MahmoudDolah/sijill/internal/store"
)

// normalize is the SPEC §8.1.2 reference normalization: role, text,
// tool_call_id, and each tool call's id, name and arguments, trimmed and
// separated by zero bytes.
func normalize(m message) string {
	parts := []string{m.Role, strings.TrimSpace(text(m.Content)), m.ToolCallID}
	for _, c := range m.ToolCalls {
		parts = append(parts, c.ID, c.Function.Name, strings.TrimSpace(c.args()))
	}
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return strings.Join(parts, "\x00")
}

// chainHashes returns hash_1..hash_n for msgs, continuing from prev ("" for
// the start of a conversation).
func chainHashes(prev string, msgs []message) []string {
	out := make([]string, len(msgs))
	for i, m := range msgs {
		h := sha256.New()
		h.Write([]byte(prev))
		h.Write([]byte{0})
		h.Write([]byte(normalize(m)))
		prev = hex.EncodeToString(h.Sum(nil))
		out[i] = prev
	}
	return out
}

// minMatch is the shortest prefix that may continue a session: through the
// first user message, which covers any system message before it (§8.1.2).
// Without a user message no prefix qualifies.
func minMatch(msgs []message) int {
	for i, m := range msgs {
		if m.Role == "user" {
			return i + 1
		}
	}
	return len(msgs) + 1
}

// chains is the in-memory index of session hash chains. It is the source
// of truth while the proxy runs; the store keeps a copy (written through the
// recorder) so it survives restarts.
type chains struct {
	mu        sync.Mutex
	bySession map[string][]string
	index     map[string]string // hash -> most recently active session with it
}

func newChains() *chains {
	return &chains{bySession: map[string][]string{}, index: map[string]string{}}
}

// load fills the index from persisted chains, oldest session first, so the
// most recently active session wins a shared prefix.
func (c *chains) load(persisted []store.Chain) {
	slices.SortStableFunc(persisted, func(a, b store.Chain) int { return strings.Compare(a.LastEventAt, b.LastEventAt) })
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, ch := range persisted {
		c.bySession[ch.SessionID] = ch.Hashes
		for _, h := range ch.Hashes {
			c.index[h] = ch.SessionID
		}
	}
}

// match is the result of looking a request up.
type match struct {
	session string
	matched int  // request messages covered by the stored chain
	stored  int  // length of the stored chain
	known   bool // the session has a chain
}

// find returns the session a request continues. With a session header the
// session is fixed and only the matched length is computed; otherwise the
// longest prefix of at least minLen messages wins.
func (c *chains) find(hashes []string, header string, minLen int) match {
	c.mu.Lock()
	defer c.mu.Unlock()
	if header != "" {
		stored, ok := c.bySession[header]
		m := match{session: header, stored: len(stored), known: ok}
		for m.matched < len(stored) && m.matched < len(hashes) && stored[m.matched] == hashes[m.matched] {
			m.matched++
		}
		return m
	}
	for k := len(hashes); k >= minLen && k >= 1; k-- {
		sid, ok := c.index[hashes[k-1]]
		if !ok {
			continue
		}
		// Each hash covers its whole prefix, so one equal hash means k equal messages.
		if stored := c.bySession[sid]; len(stored) >= k && stored[k-1] == hashes[k-1] {
			return match{session: sid, matched: k, stored: len(stored), known: true}
		}
	}
	return match{}
}

// set replaces a session's chain from position from onward and returns the
// hashes to persist.
func (c *chains) set(session string, from int, hashes []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	prev := c.bySession[session]
	if from > len(prev) {
		from = len(prev)
	}
	next := append(slices.Clone(prev[:from]), hashes...)
	c.bySession[session] = next
	for _, h := range hashes {
		c.index[h] = session
	}
}

// tail returns the last hash of a session's chain, or "".
func (c *chains) tail(session string) (string, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	h := c.bySession[session]
	if len(h) == 0 {
		return "", 0
	}
	return h[len(h)-1], len(h)
}

// forget undoes chain claims whose recording failed: each session's chain
// is cut back to where the failed write started, so the next request
// matches less and records those messages again. A later turn of the same
// session that was written may then be recorded twice; that is the price
// of never losing one.
func (c *chains) forget(writes []chainWrite) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, w := range writes {
		if h := c.bySession[w.session]; len(h) > w.from {
			c.bySession[w.session] = h[:w.from] // the index may still name the session for cut hashes; find checks bySession
		}
	}
}
