package session

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"syscall"
)

// SetInstructions changes all branches of this conversation together. The
// caller holds its session lease. No instruction text enters the transcript.
func (s *Store) SetInstructions(id string, selection *Instructions) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rewriteHeader(id, func(h *SessionHeader) { h.Instructions = selection })
}

func (s *Store) InstructionLibrary() ([]string, error) {
	data, err := os.ReadFile(filepath.Join(s.Dir, "instructions.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var paths []string
	if err := json.Unmarshal(data, &paths); err != nil {
		return nil, err
	}
	return paths, nil
}

// Don't overwrite changes made in another Arken window while the picker was open.
func (s *Store) SaveInstructionLibrary(before, after []string) error {
	if slices.Equal(before, after) {
		return nil
	}
	lock, err := s.lockDirectory(syscall.LOCK_EX)
	if err != nil {
		return err
	}
	defer lock.Close()
	current, err := s.InstructionLibrary()
	if err != nil {
		return err
	}
	if !slices.Equal(current, before) {
		return errors.New("file list changed elsewhere — reopen :instructions")
	}
	f, err := os.CreateTemp(s.Dir, ".instructions-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err := json.NewEncoder(f).Encode(after); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(s.Dir, "instructions.json"))
}
