package session

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// RecentModels reads only model and tree metadata, without retaining conversation
// bodies. All branches count as past use; editing a title or moving the leaf does
// not make a model recent. Return the number skipped so the picker can report incomplete history.
func (s *Store) RecentModels(defaultModel string) ([]string, int) {
	skipped := 0
	s.mu.RLock()
	defer s.mu.RUnlock()
	latest := map[string]time.Time{}
	paths, _ := filepath.Glob(filepath.Join(s.Dir, "*.jsonl"))
	for _, path := range paths {
		f, err := os.Open(path)
		if err != nil {
			skipped++
			continue
		}
		decoder := json.NewDecoder(f)
		var header SessionHeader
		if decoder.Decode(&header) != nil || header.Type != "session" || header.ID == "" {
			f.Close()
			skipped++
			continue
		}
		model := header.Model
		if model == "" {
			model = defaultModel
		}
		used := map[string]time.Time{}
		record := func(id, timestamp string) {
			when, err := time.Parse(time.RFC3339Nano, timestamp)
			if id != "" && err == nil && when.After(used[id]) {
				used[id] = when
			}
		}
		record(model, header.Timestamp)
		models := map[string]string{"": model}
		for {
			var entry struct {
				Type                           EntryType
				ID, ParentID, Model, Timestamp string
			}
			err = decoder.Decode(&entry)
			if err != nil {
				break
			}
			inherited, ok := models[entry.ParentID]
			if !ok || entry.Type == EntryLeaf || entry.Type == EntryProviderUsage {
				continue
			}
			if entry.Type == EntryModelChange && entry.Model != "" {
				inherited = entry.Model
			}
			models[entry.ID] = inherited
			if entry.Type == EntryModelChange || entry.Type == EntryMessage {
				record(inherited, entry.Timestamp)
			}
		}
		f.Close()
		if err != io.EOF {
			skipped++
			continue
		}
		for id, when := range used {
			if when.After(latest[id]) {
				latest[id] = when
			}
		}
	}
	ids := make([]string, 0, len(latest))
	for id := range latest {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		if latest[ids[i]].Equal(latest[ids[j]]) {
			return ids[i] < ids[j]
		}
		return latest[ids[i]].After(latest[ids[j]])
	})
	return ids, skipped
}
