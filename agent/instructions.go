package agent

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"harness/session"
	"harness/tools"
)

// The startup prompt includes the configured default. A picker selection
// always starts again at the built-in prompt, including when it is empty.
func (a *Agent) SetStartupPrompt(prompt string) { a.systemPrompt = prompt }

const maxInstructionBytes = 1 << 20

func ReadInstruction(path string) (string, error) {
	if !filepath.IsAbs(path) || !utf8.ValidString(path) {
		return "", errors.New("invalid instruction path")
	}
	if _, blocked := tools.IsPathProtected(path); blocked {
		return "", errors.New("protected path")
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("choose a regular text file")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxInstructionBytes+1))
	if err != nil {
		return "", err
	}
	if len(raw) > maxInstructionBytes {
		return "", errors.New("instruction file exceeds 1 MiB")
	}
	content := string(raw)
	if !utf8.ValidString(content) || strings.ContainsRune(content, 0) || strings.TrimSpace(content) == "" {
		return "", errors.New("choose a nonempty UTF-8 text file")
	}
	return content, nil
}

type instructionSnapshot struct {
	selection session.Instructions
	prompt    string
}

func (a *Agent) readInstructions(paths []string, previews map[string]string) (instructionSnapshot, error) {
	var b strings.Builder
	b.WriteString(a.builtInPrompt)
	for _, path := range paths {
		content, err := ReadInstruction(path)
		if err != nil {
			return instructionSnapshot{}, fmt.Errorf("%q: %w", filepath.Base(path), err)
		}
		if digest, ok := previews[path]; ok && digest != instructionDigest(content) {
			return instructionSnapshot{}, fmt.Errorf("changed since preview — Tab to review %q", filepath.Base(path))
		}
		if b.Len()-len(a.builtInPrompt)+len(content) > maxInstructionBytes {
			return instructionSnapshot{}, errors.New("combined instructions exceed 1 MiB")
		}
		b.WriteString("\n\n")
		b.WriteString(content)
	}
	prompt := b.String()
	return instructionSnapshot{session.Instructions{Paths: slices.Clone(paths), Digest: instructionDigest(prompt[len(a.builtInPrompt):])}, prompt}, nil
}

func instructionDigest(extra string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(extra))) }

func (a *Agent) currentInstructions(h session.SessionHeader) session.Instructions {
	if h.Instructions != nil {
		return *h.Instructions
	}
	var paths []string
	if a.cfg.InstructionsFile != "" {
		paths = []string{a.cfg.InstructionsFile}
	}
	return session.Instructions{Paths: paths, Digest: instructionDigest(strings.TrimPrefix(a.systemPrompt, a.builtInPrompt))}
}

func sameInstructions(x, y session.Instructions) bool {
	return x.Digest == y.Digest && slices.Equal(x.Paths, y.Paths)
}

// Freeze the approved text for the process. On restart a changed file needs
// an explicit apply before its new contents can acquire system authority.
func (a *Agent) sessionPrompt(h session.SessionHeader) (string, error) {
	if h.Instructions == nil || a.piped {
		return a.systemPrompt, nil
	}
	saved := *h.Instructions
	if cached, ok := a.promptCache[h.ID]; ok && sameInstructions(saved, cached.selection) {
		return cached.prompt, nil
	}
	snapshot, err := a.readInstructions(saved.Paths, nil)
	if err != nil {
		return "", fmt.Errorf("review :instructions — %w", err)
	}
	if !sameInstructions(snapshot.selection, saved) {
		return "", errors.New("instruction files changed — review and apply in :instructions")
	}
	a.promptCache[h.ID] = snapshot
	return snapshot.prompt, nil
}

type InstructionChoices struct {
	Active             session.Instructions
	Library            []string
	LibraryUnavailable bool
	previews           map[string]string
}

// Keep the digest of each original file, before terminal formatting. Apply
// checks it against the same read that supplies the new system message.
func (c *InstructionChoices) Preview(path string) (string, error) {
	content, err := ReadInstruction(path)
	if err != nil {
		return "", err
	}
	if c.previews == nil {
		c.previews = make(map[string]string)
	}
	c.previews[path] = instructionDigest(content)
	return content, nil
}

func (a *Agent) InstructionChoices(id string) (InstructionChoices, error) {
	tr, err := a.store.Load(id)
	if err != nil {
		return InstructionChoices{}, err
	}
	library, err := a.store.InstructionLibrary()
	return InstructionChoices{
		Active:             a.currentInstructions(tr.Header),
		Library:            library,
		LibraryUnavailable: err != nil,
	}, nil
}

// Confirmation binds the warning to the bytes just read. Recheck both
// the conversation and the files under the lease on the second Enter.
func (a *Agent) ApplyInstructions(id string, before InstructionChoices, paths, library []string, confirmed string) (warning string, err error) {
	if !a.operationMu.TryLock() {
		return "", errors.New("turn running")
	}
	defer a.operationMu.Unlock()
	unlock, err := a.lockSession(id)
	if err != nil {
		return "", err
	}
	defer unlock()
	tr, err := a.store.Load(id)
	if err != nil {
		return "", err
	}
	if !sameInstructions(before.Active, a.currentInstructions(tr.Header)) {
		return "", errors.New("selection changed elsewhere — reopen :instructions")
	}
	next, err := a.readInstructions(paths, before.previews)
	if err != nil {
		return "", err
	}
	changed := !sameInstructions(next.selection, before.Active)
	if changed && confirmed != next.selection.Digest {
		for _, e := range tr.Entries {
			if e.Type == session.EntryMessage {
				return next.selection.Digest, nil
			}
		}
	}
	if changed {
		next.selection.LegacyPromptBytes = a.legacyPromptBytes(tr)
	}
	// The shared list is optional. Leave it untouched, including on rollback.
	if before.LibraryUnavailable {
		library = before.Library
	}
	if err := a.store.SaveInstructionLibrary(before.Library, library); err != nil {
		return "", err
	}
	if changed {
		if err := a.store.SetInstructions(id, &next.selection); err != nil {
			return "", errors.Join(err, a.store.SaveInstructionLibrary(library, before.Library))
		}
	}
	a.promptCache[id] = next
	return "", nil
}

// Older replies lack their own size. Use the last approved prompt before the
// first edit as a best estimate across branches. Never require a missing file
// to be restored just to remove it from the selection.
func (a *Agent) legacyPromptBytes(tr *session.Transcript) int {
	if saved := tr.Header.Instructions; saved != nil && saved.LegacyPromptBytes != 0 {
		return saved.LegacyPromptBytes
	}
	for _, e := range tr.Entries {
		if e.Message != nil && e.Message.Role == "assistant" && e.SystemPromptBytes == 0 {
			previous, err := a.sessionPrompt(tr.Header)
			if err != nil {
				return -1 // No trustworthy baseline until the next measured reply.
			}
			return len(previous)
		}
	}
	return 0
}
