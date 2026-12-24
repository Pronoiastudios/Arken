package tui

type pickerAction int

const (
	pickerNone pickerAction = iota
	pickerConfirm
	pickerDismiss
)
