// Package spike holds the M0 SQLite driver spike (PLAN.md M0, ADR 0001).
//
// Each candidate driver gets one test file that runs the same checks from
// spike_test.go: FTS5 and JSON functions, the immutability triggers, an
// authorizer that limits reads to the v_* views (SPEC §5.1), interrupting a
// long query, and a read-only second connection alongside a WAL writer.
package spike
