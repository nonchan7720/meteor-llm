package apiformat

import "github.com/nonchan7720/meteor-llm/pkg/domain/hook"

// MaskUnread is what a guardrail does to the unread fields of the answer v.
func MaskUnread(req *hook.Request, v any) bool { return unreadOf(req).in(v) }

// MaskUnreadEvents is MaskUnread of the events of a Responses stream.
func MaskUnreadEvents(req *hook.Request, s *Stream) {
	rs := parseResponsesStream(s.Events)
	rs.maskUnread(unreadOf(req), nil)
	s.Events = rs.encoded()
}
