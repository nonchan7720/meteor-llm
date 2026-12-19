package spend

import (
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
)

// Call is a finished call to count against its scopes, as it was: the Tracker's writer prices it
// (see cost.Pricer), not the caller.
type Call struct {
	// ID is the call's id (its litellm_call_id).
	ID string
	// At is when the call ended.
	At     time.Time
	Scopes []Scope
	// Record is the call as it is priced, stripped of its content (see cost.Record.Strip).
	Record cost.Record
}
