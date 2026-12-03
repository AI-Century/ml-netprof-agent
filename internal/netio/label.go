package netio

import "unicode/utf8"

// LabelSafe makes an interface name a valid Prometheus label value. Linux
// allows any bytes in an interface name except '/', ':', whitespace and NUL,
// and client_golang panics on a label value that is not valid UTF-8, which
// took the whole agent down on every scrape (AI-Century fork fix; see
// docs/CONTRACT.md §6). Each byte that is not part of a valid UTF-8 sequence
// becomes U+FFFD, one per byte, the same rule the Rust collector uses.
func LabelSafe(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	out := make([]byte, 0, len(s)+8)
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && n == 1 {
			out = utf8.AppendRune(out, utf8.RuneError)
		} else {
			out = append(out, s[i:i+n]...)
		}
		i += n
	}
	return string(out)
}
