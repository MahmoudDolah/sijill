package conformance

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"unicode/utf8"
)

const marker = "\n…[truncated]…\n"

func testTruncation(t *testing.T, b Backend) {
	ctx := context.Background()

	exact := strings.Repeat("a", 32768)
	ev := mustGet(t, b.Store, mustAppend(t, b.Store, msg("s1", "2026-12-01T10:00:00Z", exact))[0].EventID)
	if ev.ContentTruncated || ev.BlobSHA256 != "" || *ev.Content != exact {
		t.Errorf("32,768-byte content was truncated")
	}

	// Multibyte runes so that both cut points fall inside a character, a
	// unique word only in the middle, and a secret that must be scrubbed
	// before the blob is hashed.
	full := "START " + strings.Repeat("é€", 6000) + " middleword AKIAIOSFODNN7EXAMPLE " + strings.Repeat("€é", 6000) + " END" // 30 KB each side of the middle
	scrubbed := strings.Replace(full, "AKIAIOSFODNN7EXAMPLE", "[REDACTED:aws_access_key]", 1)
	ev = mustGet(t, b.Store, mustAppend(t, b.Store, msg("s1", "2026-12-01T10:00:00Z", full))[0].EventID)

	if !ev.ContentTruncated {
		t.Fatal("content over 32,768 bytes not truncated")
	}
	sum := sha256.Sum256([]byte(scrubbed))
	if ev.BlobSHA256 != hex.EncodeToString(sum[:]) {
		t.Errorf("blob_sha256 = %s, want SHA-256 of the scrubbed content", ev.BlobSHA256)
	}
	blob, err := b.Store.GetBlob(ctx, ev.BlobSHA256)
	if err != nil || string(blob) != scrubbed {
		t.Fatalf("GetBlob = %d bytes, %v; want the full scrubbed content", len(blob), err)
	}
	c := *ev.Content
	head, tail, ok := strings.Cut(c, marker)
	if !ok || !utf8.ValidString(c) {
		t.Fatalf("indexed content lacks the marker or is invalid UTF-8")
	}
	if len(head) > 24576 || len(head) < 24573 || !strings.HasPrefix(scrubbed, head) {
		t.Errorf("head: %d bytes, want 24,573–24,576 and a prefix", len(head))
	}
	if len(tail) > 8192 || len(tail) < 8189 || !strings.HasSuffix(scrubbed, tail) {
		t.Errorf("tail: %d bytes, want 8,189–8,192 and a suffix", len(tail))
	}
	if got := ftsMatch(t, b, "middleword"); len(got) != 0 {
		t.Errorf("text dropped by truncation is indexed: %v", got)
	}
	if got := ftsMatch(t, b, "START"); len(got) != 1 {
		t.Errorf("head text not indexed: %v", got)
	}
}
