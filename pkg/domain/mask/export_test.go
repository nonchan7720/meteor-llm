package mask

// Steps is how many characters of s are read, and how many blocks of the words gone through, to find them in it.
func (m *Mask) Steps(s string) int {
	read := readEscaped(s, m.client)
	steps := len(read.chars)
	return steps + m.finder.scan(read.chars, func(word, int, int) {})
}

// Places are where the words are in s.
func (m *Mask) Places(s string) [][2]int {
	var out [][2]int
	for _, at := range m.spans(s, false) {
		out = append(out, [2]int{int(at.start), int(at.end)})
	}
	return out
}
