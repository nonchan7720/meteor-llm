// Command gen writes nfkd.txt, the compatibility decompositions of Unicode (NFKD): on each line a character, and
// then what it decomposes to. Hangul syllables are left out, as they are computed. Run it with go generate.
package main

import (
	"log"
	"os"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

func main() {
	var out strings.Builder
	for r := rune(0x80); r <= unicode.MaxRune; r++ {
		if r >= 0xAC00 && r <= 0xD7A3 || r >= 0xD800 && r <= 0xDFFF {
			continue
		}
		if s := string(r); norm.NFKD.String(s) != s {
			out.WriteString(s + norm.NFKD.String(s) + "\n")
		}
	}
	if err := os.WriteFile("nfkd.txt", []byte(out.String()), 0o644); err != nil {
		log.Fatal(err)
	}
}
