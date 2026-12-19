package spend

import (
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
)

// Call is a finished call to count against its scopes, as it was: the Tracker's writer prices it
// (see cost.Pricer), not the caller.
type Call struct {
	// ID is the call's id (its litellm_call_id).
	ID string `json:"id,omitempty"`
	// At is when the call ended.
	At time.Time `json:"at"`
	// Session is the client's session the call is part of (see SessionOf), empty for none: a
	// queue's batches are of one session.
	Session string  `json:"-"`
	Scopes  []Scope `json:"scopes"`
	// Record is the call as it is priced, stripped of its content (see cost.Record.Strip).
	Record cost.Record `json:"record"`
}
