package tui

import (
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
)

func TestEntryLogoUsesBrutalistArtworkOnlyWhenItFits(t *testing.T) {
	full := strings.TrimSuffix(arkenBrutalistLogo, "\n")
	if got := lipgloss.Width(full); got != 90 {
		t.Fatalf("brutalist logo width = %d, want 90", got)
	}
	if got := lipgloss.Height(full); got != 16 {
		t.Fatalf("brutalist logo height = %d, want 16", got)
	}

	if got := entryLogo(90, 21); got != full {
		t.Fatal("90x21 entry did not use the brutalist logo")
	}
	if got := entryLogo(89, 21); got != arkenCompactLogo {
		t.Fatal("narrow entry did not use the compact logo")
	}
	if got := entryLogo(90, 20); got != arkenCompactLogo {
		t.Fatal("short entry did not use the compact logo")
	}
}

func TestEntryHintsKeepOneStableFootprint(t *testing.T) {
	want := entryHintWidth()
	for cursor, option := range entryOptions {
		if got := lipgloss.Width(entryHint(cursor)); got != want {
			t.Errorf("hint %q width = %d, want %d", option.hint, got, want)
		}
	}
}
