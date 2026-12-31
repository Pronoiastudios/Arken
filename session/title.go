package session

import "strings"

// TruncateTitle keeps session titles on one line and at most 50 Unicode runes.
func TruncateTitle(s string) string {
	const limit = 50
	var title []rune
	for word := range strings.FieldsSeq(s) {
		if len(title) > 0 {
			if len(title) >= limit-1 {
				break
			}
			title = append(title, ' ')
		}
		for _, r := range word {
			title = append(title, r)
			if len(title) == limit {
				return string(title)
			}
		}
	}
	return string(title)
}
