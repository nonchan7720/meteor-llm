package apiformat

import "github.com/nonchan7720/meteor-llm/pkg/domain/hook"

// MaskUnread is what a guardrail does to the unread fields of the answer v, and of its tool arguments when asked.
func MaskUnread(req *hook.Request, v any, arguments bool) bool { return unreadOf(req, arguments).in(v) }

// MaskUnreadEvents is MaskUnread of the events of a Responses stream.
func MaskUnreadEvents(req *hook.Request, s *Stream, arguments bool) {
	rs := parseResponsesStream(s.Events)
	rs.maskUnread(unreadOf(req, arguments), nil)
	s.Events = rs.encoded()
}
