// Package tokenizer counts tokens with OpenAI's encodings, through tiktoken-go.
package tokenizer

import (
	"sync"

	"github.com/tiktoken-go/tokenizer"
)

// cl100k is built on first use: its vocabulary takes a moment and some memory.
var cl100k = sync.OnceValues(func() (tokenizer.Codec, error) { return tokenizer.Get(tokenizer.Cl100kBase) })

// Cl100k is the cl100k_base tokens of text. Special tokens such as <|endoftext|> are plain text, as
// LiteLLM counts them (disallowed_special=()); a text it cannot encode is 0.
func Cl100k(text string) int {
	codec, err := cl100k()
	if err != nil {
		return 0
	}
	n, err := codec.Count(text)
	if err != nil {
		return 0
	}
	return n
}
