package render

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/thezzisu/tg/v2/internal/decode"
	"github.com/thezzisu/tg/v2/internal/history"
	"github.com/thezzisu/tg/v2/internal/tgtime"
)

// WriteJSON writes `{"success":true,"data":data}` as a single JSON line.
func WriteJSON(w io.Writer, data any) error {
	return writeJSONLine(w, map[string]any{"success": true, "data": data})
}

// WriteJSONResult writes a JSON envelope with explicit success state, data,
// and optional top-level error string (used when batch operations fail partially
// or completely while still returning per-item structured details).
func WriteJSONResult(w io.Writer, success bool, data any, errMsg string) error {
	env := map[string]any{"success": success, "data": data}
	if errMsg != "" {
		env["error"] = errMsg
	}
	return writeJSONLine(w, env)
}

// WriteJSONError writes `{"success":false,"error":msg}` as a single JSON line.
func WriteJSONError(w io.Writer, msg string) error {
	return writeJSONLine(w, map[string]any{"success": false, "error": msg})
}

func writeJSONLine(w io.Writer, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return fmt.Errorf("encode JSON: %w", err)
	}
	_, err := w.Write(buf.Bytes())
	return err
}

func jsonTime(ts int64, loc *time.Location) map[string]any {
	return map[string]any{"local": tgtime.FormatLocal(ts, loc), "unix": ts}
}

// SessionsJSON renders `tg sessions --json` and `tg unread --json`.
func SessionsJSON(w io.Writer, list history.SessionList, query string, loc *time.Location) error {
	items := make([]map[string]any, len(list.Sessions))
	for i, s := range list.Sessions {
		items[i] = map[string]any{
			"rank": i + 1, "username": s.Username, "display_name": s.DisplayName,
			"unread_count": s.UnreadCount, "last_active": jsonTime(s.LastActive, loc),
		}
	}
	data := map[string]any{"sessions": items, "matched": list.Matched, "total": list.Total, "filtered": list.Filtered}
	if query != "" {
		data["query"] = query
	}
	return WriteJSON(w, data)
}

// MessagesJSON renders `tg messages --json`.
func MessagesJSON(w io.Writer, page history.MessagePage, loc *time.Location) error {
	items := make([]map[string]any, len(page.Messages))
	for i, m := range page.Messages {
		row := map[string]any{
			"time": jsonTime(m.CreateTime, loc), "sender": m.Sender,
			"type": decode.TypeOf(m.LocalType).Label(), "local_type": m.LocalType, "content": m.Content,
		}
		if m.HasLocalID && m.LocalID != 0 {
			row["local_id"] = m.LocalID
		}
		if m.SenderID != "" {
			row["sender_id"] = m.SenderID
		}
		items[i] = row
	}
	data := map[string]any{
		"username": page.Username, "display_name": page.DisplayName,
		"count": len(items), "messages": items,
	}
	if page.HasHistory {
		data["history_start"] = jsonTime(page.HistoryStart, loc)
	}
	return WriteJSON(w, data)
}

// SearchJSON renders `tg search --json`.
func SearchJSON(w io.Writer, query string, res history.SearchResults, loc *time.Location) error {
	items := make([]map[string]any, len(res.Hits))
	for i, h := range res.Hits {
		items[i] = map[string]any{
			"rank": i + 1, "session": h.Session, "session_display": h.SessionDisplay,
			"time": jsonTime(h.CreateTime, loc), "local_type": h.LocalType, "content": h.Content,
		}
	}
	return WriteJSON(w, map[string]any{"query": query, "count": len(items), "has_more": res.HasMore, "hits": items})
}

// MembersJSON renders `tg members --json`.
func MembersJSON(w io.Writer, r history.MemberReport, loc *time.Location) error {
	items := make([]map[string]any, len(r.Members))
	for i, m := range r.Members {
		var spoke any
		if m.HasSpoken {
			spoke = jsonTime(m.LastSpoke, loc)
		}
		items[i] = map[string]any{
			"rank": i + 1, "username": m.Username, "display_name": m.DisplayName,
			"is_owner": m.IsOwner, "message_count": m.MessageCount, "last_spoke": spoke,
		}
	}
	data := map[string]any{
		"group": r.GroupUsername, "group_display_name": r.GroupDisplayName,
		"total_members": r.TotalMembers, "listed_members": len(items), "members": items,
	}
	if r.HasHistory {
		data["history_start"] = jsonTime(r.HistoryStart, loc)
		data["history_end"] = jsonTime(r.HistoryEnd, loc)
	}
	if r.InactiveSince.Set {
		data["inactive_since"] = jsonTime(r.InactiveSince.At, loc)
	}
	return WriteJSON(w, data)
}

// MemberFriendsJSON renders `tg members --friends --json`.
func MemberFriendsJSON(w io.Writer, r history.MemberFriendReport) error {
	items := make([]map[string]string, len(r.Friends))
	for i, f := range r.Friends {
		items[i] = map[string]string{"username": f.Username, "display_name": f.DisplayName}
	}
	return WriteJSON(w, map[string]any{
		"group": r.GroupUsername, "group_display_name": r.GroupDisplayName,
		"cached_members": r.CachedMembers, "confirmed_friends": len(items), "friends": items,
	})
}

// DoctorJSON renders `tg doctor --json` aligned with agent-browser doctor.
func DoctorJSON(w io.Writer, r DoctorReport) error {
	var pass, warn, fail int
	checks := make([]map[string]any, len(r.Checks))
	for i, c := range r.Checks {
		status := "info"
		switch c.Status {
		case StatusOK:
			status, pass = "pass", pass+1
		case StatusMissing:
			if c.Label == "keys" || c.Label == "source db dir" || c.Label == "session db" || c.Label == "message FTS" {
				status, fail = "fail", fail+1
			} else {
				status, warn = "warn", warn+1
			}
		case StatusError:
			status, fail = "fail", fail+1
		}
		item := map[string]any{"check": c.Label, "status": status}
		if c.Detail != "" {
			item["detail"] = c.Detail
		}
		checks[i] = item
	}
	payload := map[string]any{
		"success": fail == 0,
		"summary": map[string]int{"pass": pass, "warn": warn, "fail": fail},
		"checks":  checks,
	}
	if s := r.Session; s != nil {
		switch s.Kind {
		case SessionResolved:
			payload["session"] = map[string]any{
				"query": s.Query, "outcome": "resolved", "username": s.Probe.Username,
				"display_name": s.Probe.DisplayName, "table_name": s.Probe.TableName,
				"message_rows": s.Probe.MessageCount, "databases": s.Probe.MatchingDBs,
			}
		case SessionFailed:
			payload["success"] = false
			payload["session"] = map[string]any{"query": s.Query, "outcome": "failed", "error": s.Error}
		case SessionUnavailable:
			payload["session"] = map[string]any{"query": s.Query, "outcome": "unavailable"}
		}
	}
	return writeJSONLine(w, payload)
}
