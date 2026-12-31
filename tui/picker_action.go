package tui

type pickerAction int

const (
	pickerNone pickerAction = iota
	pickerConfirm
	pickerDismiss
)

func movePickerCursor(key string, cur, n, page int) int {
	// A wider or taller terminal can move the last page up. Start from
	// the position actually shown, even on the first key after a resize.
	last := max(0, n-1)
	cur = clampInt(cur, 0, last)
	switch key {
	case "up":
		cur--
	case "down":
		cur++
	case "pgup":
		cur -= page
	case "pgdown":
		cur += page
	case "home":
		cur = 0
	case "end":
		cur = last
	}
	return clampInt(cur, 0, last)
}
