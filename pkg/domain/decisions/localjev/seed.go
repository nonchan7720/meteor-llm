package localjev

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
)

// RequestSeed is LocalJev's requestSeed: the first 4 bytes, big-endian, of the sha256 of the request's state and
// questions as one JSON array with every object's keys sorted (stableStringify). The questions are as LocalJev's
// validation leaves them: {type, instructions, criteria}, a missing instruction null, a noul's criteria
// {"true": …, "false": …}.
//
// LocalJev sorts the keys with localeCompare (ICU); meteor-llm sorts ASCII keys the same way and an object with any
// other key by UTF-16 code units, so a seed can differ from LocalJev's when an object has a non-ASCII key.
func RequestSeed(state json.RawMessage, questions []Question) (uint32, error) {
	s, err := parseOptional(state)
	if err != nil {
		return 0, fmt.Errorf("state: %w", err)
	}
	qs := object()
	for _, q := range questions {
		instructions, err := parseOptional(q.Instructions)
		if err != nil {
			return 0, fmt.Errorf("question %q: instructions: %w", q.Name, err)
		}
		criteria, err := parseOptional(q.Criteria)
		if err != nil {
			return 0, fmt.Errorf("question %q: criteria: %w", q.Name, err)
		}
		if q.Type == KindNoul {
			yes, _ := criteria.get("true")
			no, _ := criteria.get("false")
			criteria = object("true", orNull(yes), "false", orNull(no))
		}
		qs.set(q.Name, object("type", stringValue(q.Type), "instructions", orNull(instructions), "criteria", orNull(criteria)))
	}
	sum := sha256.Sum256([]byte(stringify(arrayValue(orNull(s), qs), true)))
	return binary.BigEndian.Uint32(sum[:4]), nil
}

// orNull is v ?? null.
func orNull(v *value) *value {
	if v == nil {
		return nullValue()
	}
	return v
}

// CallSeed is the seed of a call: the request's seed, plus 104729 for each group before it and 7919 for each attempt
// before it, as a uint32 (LocalJev's seed + group*104_729 + attempt*7_919 >>> 0).
func CallSeed(requestSeed uint32, group, attempt int) uint32 {
	return requestSeed + uint32(group)*104729 + uint32(attempt)*7919
}
