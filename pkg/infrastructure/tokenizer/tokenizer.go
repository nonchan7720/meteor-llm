// Package tokenizer counts tokens with OpenAI's encodings, through tiktoken-go.
package tokenizer

import (
	"sync"

	"github.com/tiktoken-go/tokenizer"
)

// The encodings are built on first use: their vocabularies take a moment and some memory.
var (
	cl100k = sync.OnceValues(func() (tokenizer.Codec, error) { return tokenizer.Get(tokenizer.Cl100kBase) })
	o200k  = sync.OnceValues(func() (tokenizer.Codec, error) { return tokenizer.Get(tokenizer.O200kBase) })
)

// Cl100k is the cl100k_base tokens of text. Special tokens such as <|endoftext|> are plain text, as
// LiteLLM counts them (disallowed_special=()); a text it cannot encode is 0.
func Cl100k(text string) int { return count(cl100k, text) }

// O200k is the o200k_base tokens of text, counted as Cl100k counts it.
func O200k(text string) int { return count(o200k, text) }

func count(encoding func() (tokenizer.Codec, error), text string) int {
	codec, err := encoding()
	if err != nil {
		return 0
	}
	n, err := codec.Count(text)
	if err != nil {
		return 0
	}
	return n
}
