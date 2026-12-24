package tui

import "charm.land/bubbletea/v2"

type screenID int

const (
	screenEntry screenID = iota
	screenNewflow
	screenResume
	screenMain
)

type navMsg struct {
	to    screenID
	from  screenID
	sess  string
	dir   string
	model string
	// startDir/seedModel seed the new-session flow when navigating to
	// screenNewflow from inside a session. Empty preserves the entry
	// behavior: process launch dir + config default model.
	// from is also preserved through newflow done/created into screenMain
	// so the flow can seed folder/model; fresh-session mode no longer
	// depends on it — every fresh session follows start_in_discuss.
	startDir  string
	seedModel string
}

func nav(to screenID) tea.Cmd {
	return func() tea.Msg { return navMsg{to: to, from: screenEntry} }
}

func navFrom(to, from screenID) tea.Cmd {
	return func() tea.Msg { return navMsg{to: to, from: from} }
}

func navFromDir(to, from screenID, startDir, seedModel string) tea.Cmd {
	return func() tea.Msg { return navMsg{to: to, from: from, startDir: startDir, seedModel: seedModel} }
}
