package responseid

import (
	"net/http"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

func forbidden(detail string) error {
	return &hook.HTTPError{StatusCode: http.StatusForbidden, Class: "HTTPException", Refused: hook.RefusedByHook, Detail: "Forbidden. " + detail}
}

// unmanaged refuses an id the proxy did not encrypt.
func unmanaged() error {
	return forbidden("This response id was not issued by this proxy, so the proxy cannot tell who owns it. To let keys address responses " +
		"this proxy did not issue, set general_settings::allow_unmanaged_response_ids to True in the config.yaml file.")
}

// unowned refuses a response made for a caller with no identity.
func unowned() error { return forbidden("This response id has no associated owner") }

// notOwned refuses a response of another user or team (whose).
func notOwned(whose string) error {
	return forbidden("The response id is not associated with the " + whose + ", who this key belongs to. To disable this security feature, " +
		"set general_settings::disable_responses_id_security to True in the config.yaml file.")
}

// unmanagedItem refuses an item the proxy has no record of.
func unmanagedItem() error {
	return forbidden("The input references an item this proxy has no record of, so the proxy cannot tell who owns it. Send the item with its " +
		"content instead. To let keys reference items this proxy has no record of, set general_settings::allow_unmanaged_response_ids to True " +
		"in the config.yaml file.")
}

// notOwnedItem refuses an item given to others (whose, see Item.whose).
func notOwnedItem(whose string) error {
	if whose == noOne {
		return forbidden("An item of the input has no associated owner")
	}
	return forbidden("An item of the input is not associated with the " + whose + ", who this key belongs to. " + securityOff)
}

const securityOff = "To disable this security feature, set general_settings::disable_responses_id_security to True in the config.yaml file."

// unmanagedContainer refuses a container the proxy has no record of.
func unmanagedContainer() error {
	return forbidden("The request names a container this proxy has no record of, so the proxy cannot tell who owns it. To let keys use " +
		"containers this proxy has no record of, set general_settings::allow_unmanaged_response_ids to True in the config.yaml file.")
}

// notOwnedObject refuses a container or a file (kind) of others (whose, see Item.whose).
func notOwnedObject(kind, whose string) error {
	if whose == noOne {
		return forbidden("A " + kind + " the request names has no associated owner")
	}
	return forbidden("A " + kind + " the request names is not associated with the " + whose + ", who this key belongs to. " + securityOff)
}
