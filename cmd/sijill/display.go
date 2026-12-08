package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/MahmoudDolah/sijill/internal/tools"
)

// The display functions render a successful tool result for people. They
// decode the same JSON the model gets, so the CLI never shows anything the
// tool did not return.

func displayDescribe(w io.Writer, raw json.RawMessage) error {
	var out tools.DescribeOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		return err
	}
	if s := out.Store; s != nil {
		fmt.Fprintf(w, "store       %d events in %d sessions, %s to %s\n", s.EventCount, s.SessionCount, deref(s.FirstTS), deref(s.LastTS))
		fmt.Fprintf(w, "version     sijill %s, schema %s\n", s.SijillVersion, s.SchemaVersion)
	}
	if out.Facts != nil {
		fmt.Fprintf(w, "\nfacts (%d)\n", len(out.Facts))
		for _, f := range out.Facts {
			fmt.Fprintf(w, "  %s = %s%s\n", f.Key, f.Value, staleMark(f.Stale))
		}
	}
	if out.RecentSessions != nil {
		fmt.Fprintf(w, "\nrecent sessions\n")
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		for _, s := range out.RecentSessions {
			title := deref(s.Title)
			if s.TitleStale != nil && *s.TitleStale {
				title += " (stale)"
			}
			fmt.Fprintf(tw, "  %s\t%s\t%d events\t%s\t%s\n", s.SessionID, s.LastEventAt, s.EventCount, deref(s.Project), title)
			if s.Summary != nil {
				fmt.Fprintf(tw, "  \t\t\t\t%s\n", *s.Summary)
			}
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}
	if out.Views != nil {
		fmt.Fprintf(w, "\nviews\n")
		for _, v := range out.Views {
			names := make([]string, len(v.Columns))
			for i, c := range v.Columns {
				names[i] = c.Name
			}
			fmt.Fprintf(w, "  %s(%s)\n    %s\n", v.Name, strings.Join(names, ", "), v.Description)
		}
	}
	if out.Help != "" {
		fmt.Fprintf(w, "\n%s\n", out.Help)
	}
	return nil
}

func displaySearch(w io.Writer, raw json.RawMessage) error {
	var out tools.SearchOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		return err
	}
	for _, h := range out.Hits {
		what := h.Actor + "/" + h.Kind
		if h.Name != nil {
			what += " " + *h.Name
		}
		session := h.SessionID
		if h.SessionTitle != nil {
			session += " " + fmt.Sprintf("%q", *h.SessionTitle)
		}
		fmt.Fprintf(w, "%s  %s #%d  %s  %s\n    %s\n", h.TS, session, h.Seq, what, h.EventID, oneLine(h.Snippet))
	}
	switch {
	case len(out.Hits) == 0:
		fmt.Fprintln(w, "no matches")
	case out.TotalEstimate != nil:
		fmt.Fprintf(w, "\n%d of %d", len(out.Hits), *out.TotalEstimate)
		if out.NextOffset != nil {
			fmt.Fprintf(w, "; more with --offset %d", *out.NextOffset)
		}
		fmt.Fprintln(w)
	}
	fmt.Fprintf(w, "query: %s\n", out.QueryUsed)
	if out.Hint != nil {
		fmt.Fprintf(w, "hint: %s\n", *out.Hint)
	}
	return nil
}

func displayRead(w io.Writer, raw json.RawMessage) error {
	var out tools.ReadOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		return err
	}
	if s := out.Session; s != nil {
		fmt.Fprintf(w, "session %s, %d events, %s to %s\n", s.SessionID, s.EventCount, s.StartedAt, s.LastEventAt)
		if out.HasMoreBefore != nil && *out.HasMoreBefore {
			fmt.Fprintln(w, "  … earlier events")
		}
	}
	for _, e := range out.Events {
		what := e.Actor + "/" + e.Kind
		if e.Name != nil {
			what += " " + *e.Name
		}
		var flags []string
		if e.Redacted {
			flags = append(flags, "redacted")
		}
		if e.ContentTruncated {
			flags = append(flags, "truncated")
		}
		mark := ""
		if len(flags) > 0 {
			mark = "  [" + strings.Join(flags, ", ") + "]"
		}
		fmt.Fprintf(w, "\n#%d  %s  %s  %s%s\n", e.Seq, e.TS, what, e.EventID, mark)
		if e.Content != nil {
			for _, line := range strings.Split(*e.Content, "\n") {
				fmt.Fprintf(w, "    %s\n", line)
			}
		}
	}
	if out.HasMoreAfter != nil && *out.HasMoreAfter {
		fmt.Fprintln(w, "\n  … later events")
	}
	if len(out.MissingEventIDs) > 0 {
		fmt.Fprintf(w, "\nnot found: %s\n", strings.Join(out.MissingEventIDs, ", "))
	}
	return nil
}

func displayQuery(w io.Writer, raw json.RawMessage) error {
	var out tools.QueryOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		return err
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, strings.Join(out.Columns, "\t"))
	for _, row := range out.Rows {
		cells := make([]string, len(row))
		for i, v := range row {
			switch x := v.(type) {
			case nil:
				cells[i] = "NULL"
			case string:
				cells[i] = oneLine(x)
			default:
				cells[i] = fmt.Sprint(x)
			}
		}
		fmt.Fprintln(tw, strings.Join(cells, "\t"))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	more := ""
	if out.Truncated {
		more = ", truncated"
	}
	fmt.Fprintf(w, "(%d rows%s, %.1f ms)\n", out.RowCount, more, out.ElapsedMS)
	return nil
}

func deref(s *string) string {
	if s == nil {
		return "-"
	}
	return *s
}

func staleMark(stale bool) string {
	if stale {
		return " (stale)"
	}
	return ""
}

// oneLine collapses whitespace so a snippet or cell stays on one line.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
