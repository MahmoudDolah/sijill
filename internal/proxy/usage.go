package proxy

import "encoding/json"

var usageKeys = [3]string{"prompt_tokens", "completion_tokens", "total_tokens"}

// usageSum adds up a turn's usage over its upstream rounds (SPEC §8.1.6
// rule 6, §8.1.7 rule 5): the token counts are summed, every other field
// comes from the last round that reported usage.
type usageSum struct {
	last map[string]json.RawMessage
	sums [3]int64 // prompt, completion, total
}

// add takes one round's usage object; null or malformed usage is ignored.
func (u *usageSum) add(raw json.RawMessage) {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return
	}
	u.last = m
	for i, k := range usageKeys {
		var n int64
		if json.Unmarshal(m[k], &n) == nil {
			u.sums[i] += n
		}
	}
}

// total is the turn's usage, or nil if no round reported any.
func (u *usageSum) total() map[string]json.RawMessage {
	if u.last == nil {
		return nil
	}
	out := make(map[string]json.RawMessage, len(u.last))
	for k, v := range u.last {
		out[k] = v
	}
	for i, k := range usageKeys {
		out[k] = mustJSON(u.sums[i])
	}
	return out
}
