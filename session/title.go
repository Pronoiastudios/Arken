package session

// TruncateTitle keeps session titles on one line and at most 50 Unicode runes.
func TruncateTitle(s string) string {
	r := []rune(s)
	for i := range r {
		if r[i] == '\n' || r[i] == '\r' || r[i] == '\t' {
			r[i] = ' '
		}
	}
	if len(r) > 50 {
		r = r[:50]
	}
	return string(r)
}
