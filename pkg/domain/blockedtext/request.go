package blockedtext

import (
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// Of is the refused call of req (whose Block is set) and its texts: what the guardrail refused, and the
// conversation of the request as a log would hold it.
func Of(req *hook.Request, at time.Time) (Call, Texts) {
	b := req.Block
	c := Call{
		ID: req.CallID, At: at, KeyHash: req.Auth.APIKeyHash, KeyAlias: req.Auth.KeyAlias, UserID: req.Auth.UserID, TeamID: req.Auth.TeamID,
		GuardrailName: b.GuardrailName, Mode: b.Mode, Direction: Input, CallType: string(req.CallType), Model: req.Model,
	}
	if req.Auth.UserRole == hook.RoleProxyAdmin {
		c.KeyHash = callback.MasterKeyHash
	}
	if b.Answer {
		c.Direction = Output
	}
	return c, Texts{Refused: b.Texts, Request: callback.LoggedMessages(req)}
}
