package proxy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"sync"

	"github.com/MahmoudDolah/sijill/internal/store"
)

// normalize is the SPEC §8.1.2 reference normalization: role, text,
// tool_call_id, and each tool call's id, name and canonical arguments,
// trimmed and separated by zero bytes.
func normalize(m message) string {
	parts := []string{m.Role, strings.TrimSpace(text(m.Content)), m.ToolCallID}
	for _, c := range m.ToolCalls {
		parts = append(parts, c.ID, c.Function.Name, canonicalArgs(c.args()))
	}
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return strings.Join(parts, "\x00")
}

// canonicalArgs re-encodes a tool call's JSON arguments with sorted keys,
// no insignificant whitespace and numbers as float64, so a client that
// parses and re-serializes the arguments it got back still matches the
// chain (§8.1.2). Arguments that are not JSON are only trimmed.
func canonicalArgs(args string) string {
	args = strings.TrimSpace(args)
	var v any
	if json.Unmarshal([]byte(args), &v) != nil {
		return args
	}
	out, err := json.Marshal(v) // encoding/json writes map keys sorted
	if err != nil {
		return args
	}
	return string(out)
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
	// pending holds, per session, the turns that claimed its chain and whose
	// recording is not queued yet, in claim order; see claim and commit.
	pending map[string][]*slot
	// unmarked holds, per session, how many messages after its chain a lost
	// turn had dropped: the compaction marker saying so was lost with it.
	// The session's next claim counts them as stored, so it diverges and
	// writes the marker.
	unmarked map[string]int
}

// slot is a turn's place in its session's recording order.
type slot struct {
	j       job
	ready   bool
	matched int // request messages the claim found already in the chain
	stored  int // length of the chain at the claim (match.stored)
	// orphaned is set when some of those matched messages turned out not to
	// be recorded (forgetLocked). The turn's events are still recorded, but
	// it no longer touches the chain: that would claim the lost messages again.
	orphaned bool
}

func newChains() *chains {
	return &chains{bySession: map[string][]string{}, index: map[string]string{}, pending: map[string][]*slot{}, unmarked: map[string]int{}}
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
	stored  int  // length of the stored chain, with unmarked messages
	known   bool // the session has a chain
}

// claim finds the session a request continues and, in the same critical
// section, makes the request's messages that session's chain. fresh is the
// session to use when nothing matches. Doing both under one lock is what
// keeps two overlapping requests of one conversation (a client retry,
// parallel sub-agents) from both recording the same new messages: the
// second one finds them already claimed (§8.1.3).
//
// The returned slot is the turn's place in the session's recording order,
// which commit uses.
func (c *chains) claim(hashes []string, header string, minLen int, fresh string) (match, *slot) {
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.find(hashes, header, minLen)
	if m.session == "" {
		m.session = fresh
	}
	m.stored += c.unmarked[m.session]
	delete(c.unmarked, m.session) // this turn reports them now
	c.set(m.session, m.matched, hashes[m.matched:])
	sl := &slot{matched: m.matched, stored: m.stored}
	c.pending[m.session] = append(c.pending[m.session], sl)
	return m, sl
}

// commit hands over a finished turn's recording and queues, in claim
// order, every turn of the session that is ready. A turn that finishes
// before an earlier overlapping turn of its session waits for it, so the
// log keeps the order in which the turns claimed the chain (its question
// before any answer to it). Nothing blocks: the earlier turn queues both.
//
// queue reports whether it took the job. It runs with c.mu held, so it must
// neither block nor call back into c; commit itself forgets a job that was
// not taken, before any later turn can match its messages.
func (c *chains) commit(session string, sl *slot, j job, queue func(job) bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	sl.j, sl.ready = j, true
	q := c.pending[session]
	for len(q) > 0 && q[0].ready {
		head := q[0]
		q = q[1:]
		if len(q) == 0 {
			delete(c.pending, session) // keep the map to sessions with turns in flight
		} else {
			c.pending[session] = q
		}
		if head.orphaned {
			head.j.chains = nil
		}
		if !queue(head.j) {
			c.forgetLocked(head.j.chains)
		}
	}
}

// find returns the session a request continues. With a session header the
// session is fixed and only the matched length is computed; otherwise the
// longest prefix of at least minLen messages wins. The caller holds c.mu.
func (c *chains) find(hashes []string, header string, minLen int) match {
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

// set replaces a session's chain from position from onward. The caller
// holds c.mu.
func (c *chains) set(session string, from int, hashes []string) {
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

// extend makes base followed by next the session's chain, where base is
// the chain of the request a response answers. It returns the position
// the chain changed from and the hashes from there on, to persist.
// Usually the stored chain still starts with base and only next is new;
// if an overlapping request replaced it meanwhile, the response's
// conversation, being the latest to finish, becomes the chain. An orphaned
// turn changes nothing (commit also discards its chain updates).
func (c *chains) extend(session string, sl *slot, base, next []string) (int, []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if sl.orphaned {
		return len(c.bySession[session]), nil
	}
	stored := c.bySession[session]
	p := 0
	for p < len(stored) && p < len(base) && stored[p] == base[p] {
		p++
	}
	full := append(slices.Clone(base), next...)
	c.set(session, p, full[p:])
	return p, full[p:]
}

// forget undoes chain claims whose recording was lost (dropped or failed):
// each session's chain is cut back to where the lost write started, so the
// next request matches less and records those messages again. A later turn
// of the same session that was written may then be recorded twice; that is
// the price of never losing one.
func (c *chains) forget(writes []chainWrite) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.forgetLocked(writes)
}

// forgetLocked is forget for a caller that holds c.mu. Turns still in
// flight that matched any of the lost messages are orphaned, so they do
// not put those messages back into the chain when they finish. So is a turn
// that saw no divergence only because the lost turn had cut the chain where
// it matched; the next request then reports it. The dropped messages are
// counted, not restored: they may include claims that were lost themselves.
func (c *chains) forgetLocked(writes []chainWrite) {
	for _, w := range writes {
		h := c.bySession[w.session]
		replaced := len(h) > w.from && len(w.hashes) > 0 && h[w.from] != w.hashes[0] // a later turn diverged, with its own marker
		if w.dropped > 0 && !replaced {
			c.unmarked[w.session] = max(c.unmarked[w.session], w.dropped)
		}
		if w.from == 0 && c.unmarked[w.session] == 0 {
			delete(c.bySession, w.session) // nothing left: a session named by the client starts over
		} else if len(h) > w.from {
			c.bySession[w.session] = h[:w.from] // the index may still name the session for cut hashes; find checks bySession
		}
		for _, sl := range c.pending[w.session] {
			if sl.matched > w.from || (w.dropped > 0 && sl.stored == w.from) {
				sl.orphaned = true
			}
		}
	}
}
