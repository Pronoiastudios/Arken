package session

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

type EntryType string

const (
	EntryMessage         EntryType = "message"
	EntryCustomMessage   EntryType = "custom_message"
	EntryBranchSummary   EntryType = "branch_summary"
	EntryCompaction      EntryType = "compaction"
	EntryModelChange     EntryType = "model_change"
	EntryReasoningChange EntryType = "reasoning_change"
	EntryActiveTools     EntryType = "active_tools_change"
	EntryLabel           EntryType = "label"
	EntryProviderUsage   EntryType = "provider_usage"
	EntryLeaf            EntryType = "leaf"
)

const FormatVersion = 1

// Include the newline in the writer bound; Scanner needs room for it too.
const maxRecordBytes = 64 * 1024 * 1024

// Nil inherits the startup default. An explicit empty selection means built-in only.
type Instructions struct {
	Paths             []string `json:"paths"`
	Digest            string   `json:"digest"`
	LegacyPromptBytes int      `json:"legacyPromptBytes,omitempty"`
}

type SessionHeader struct {
	Type      string `json:"type"`
	Version   int    `json:"version"`
	ID        string `json:"id"`
	Timestamp string `json:"timestamp"`
	CWD       string `json:"cwd"`
	Title     string `json:"title"`
	Model     string `json:"model,omitempty"`

	Instructions *Instructions `json:"instructions,omitempty"`
}

type ToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	// JSON encoders normalize RawMessage whitespace. Keep the provider's
	// original string separately for lossless replay; old sessions use Arguments.
	ArgumentsText string `json:"argumentsText,omitempty"`
}

func (c ToolCall) ArgumentString() string {
	if c.ArgumentsText != "" {
		return c.ArgumentsText
	}
	return string(c.Arguments)
}

type MessagePayload struct {
	Role       string     `json:"role"`
	Piped      bool       `json:"piped,omitempty"` // user input restricted for this turn only
	Text       string     `json:"text,omitempty"`
	Images     []string   `json:"images,omitempty"`
	ToolCalls  []ToolCall `json:"toolCalls,omitempty"`
	ToolCallID string     `json:"toolCallId,omitempty"`
	IsError    bool       `json:"isError,omitempty"`
}

type Entry struct {
	Type      EntryType `json:"type"`
	ID        string    `json:"id"`
	ParentID  string    `json:"parentId,omitempty"`
	Timestamp string    `json:"timestamp"`

	Message           *MessagePayload `json:"message,omitempty"`
	SystemPromptBytes int             `json:"systemPromptBytes,omitempty"`
	RawResponse       json.RawMessage `json:"rawResponse,omitempty"`
	TurnID            string          `json:"turnId,omitempty"`
	Parts             []MessagePart   `json:"parts,omitempty"`

	CustomType   string `json:"customType,omitempty"`
	Content      string `json:"content,omitempty"`
	ModelContent string `json:"modelContent,omitempty"` // optional model-facing version of a custom message
	Display      bool   `json:"display,omitempty"`

	Summary           string `json:"summary,omitempty"`
	FromID            string `json:"fromId,omitempty"`
	FirstKeptEntryID  string `json:"firstKeptEntryId,omitempty"`
	TokensBefore      int64  `json:"tokensBefore,omitempty"`
	SummaryPromptHash string `json:"summaryPromptHash,omitempty"`

	Label    string   `json:"label,omitempty"`
	TargetID string   `json:"targetId,omitempty"`
	Model    string   `json:"model,omitempty"`
	Effort   string   `json:"effort,omitempty"`
	ToolsOn  []string `json:"toolsOn,omitempty"`
	ToolsOff []string `json:"toolsOff,omitempty"`
}

// MessagePart addresses bytes in answer or visible reasoning, not a copy of
// the text. Missing parts retain the legacy display order.
type MessagePart struct {
	Kind  string `json:"kind"`
	Start int    `json:"start"`
	End   int    `json:"end"`
}

func NewID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic("session: entropy unavailable: " + err.Error())
	}
	return hex.EncodeToString(b)
}

func Now() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}

type Transcript struct {
	Header  SessionHeader
	Entries []Entry
	LeafID  string
	HasLeaf bool
	// BranchID changes on explicit navigation, not ordinary append-and-select batches.
	BranchID string
}

var knownTypes = map[EntryType]bool{
	EntryMessage: true, EntryCustomMessage: true, EntryBranchSummary: true,
	EntryCompaction: true, EntryModelChange: true, EntryReasoningChange: true,
	EntryActiveTools: true, EntryLabel: true, EntryProviderUsage: true,
	EntryLeaf: true,
}

func parseHeader(line []byte, id string) (SessionHeader, error) {
	var h SessionHeader
	if err := json.Unmarshal(line, &h); err != nil {
		return h, err
	}
	if h.Type != "session" || h.ID == "" {
		return h, errors.New("invalid session header")
	}
	if id != "" && h.ID != id {
		return h, errors.New("header id does not match filename")
	}
	return h, nil
}

func Parse(data []byte) (*Transcript, error) {
	t := &Transcript{}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 1024*1024), maxRecordBytes)
	lineNo := 0
	var precedingID string
	for sc.Scan() {
		lineNo++
		b := bytes.TrimSpace(sc.Bytes())
		if len(b) == 0 {
			continue
		}
		if t.Header.ID == "" {
			h, err := parseHeader(b, "")
			if err != nil {
				return nil, fmt.Errorf("line %d: %w", lineNo, err)
			}
			t.Header = h
			continue
		}
		var e Entry
		if err := json.Unmarshal(b, &e); err != nil {
			return nil, fmt.Errorf("line %d: %w", lineNo, err)
		}
		if err := ValidateEntry(&e); err != nil {
			return nil, fmt.Errorf("line %d: %w", lineNo, err)
		}
		if e.Type == EntryLeaf {
			if precedingID == "" || precedingID != e.TargetID {
				t.BranchID = e.ID
			}
			precedingID = ""
			t.LeafID = e.TargetID
			t.HasLeaf = true
			continue
		}
		precedingID = e.ID
		if e.Type == EntryBranchSummary {
			t.BranchID = e.ID
		}
		t.Entries = append(t.Entries, e)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("reading session file: %w", err)
	}
	if t.Header.ID == "" {
		return nil, errors.New("session file has no header")
	}
	return t, nil
}

func (t *Transcript) TipID() string {
	if t.HasLeaf || t.LeafID != "" {
		return t.LeafID
	}
	for i := len(t.Entries) - 1; i >= 0; i-- {
		// Legacy sessions may have no explicit leaf marker. Standalone
		// accounting is never a conversation turn or a branch selection.
		if t.Entries[i].Type != EntryProviderUsage {
			return t.Entries[i].ID
		}
	}
	return ""
}

// CommonAncestor returns the ID of the common ancestor of two entries.
// Valid paths with distinct first entries meet at the implicit session root ("").
func (t *Transcript) CommonAncestor(a, b string) (string, error) {
	pathA, err := t.PathTo(a)
	if err != nil {
		return "", err
	}
	pathB, err := t.PathTo(b)
	if err != nil {
		return "", err
	}
	seen := map[string]bool{}
	for _, e := range pathA {
		seen[e.ID] = true
	}
	for i := len(pathB) - 1; i >= 0; i-- {
		if seen[pathB[i].ID] {
			return pathB[i].ID, nil
		}
	}
	return "", nil
}

func (t *Transcript) PathTo(id string) ([]Entry, error) {
	return t.pathTo(id, "no entry %s")
}

func (t *Transcript) pathTo(id, missing string) ([]Entry, error) {
	if id == "" {
		return nil, nil
	}
	byID := map[string]Entry{}
	for _, e := range t.Entries {
		byID[e.ID] = e
	}
	var path []Entry
	cur, ok := byID[id]
	if !ok {
		return nil, fmt.Errorf(missing, id)
	}
	seen := map[string]bool{}
	for {
		if seen[cur.ID] {
			return nil, errors.New("session tree contains a cycle")
		}
		seen[cur.ID] = true
		path = append(path, cur)
		if cur.ParentID == "" {
			break
		}
		cur, ok = byID[cur.ParentID]
		if !ok {
			return nil, fmt.Errorf("entry %s has missing parent %s", path[len(path)-1].ID, path[len(path)-1].ParentID)
		}
	}
	for i, j := 0, len(path)-1; i < j; i, j = i+1, j-1 {
		path[i], path[j] = path[j], path[i]
	}
	return path, nil
}

// PathToLeaf returns the full chronological branch, including compacted history.
// ContextEntries is the separate compaction-aware view for requests and display.
func (t *Transcript) PathToLeaf() ([]Entry, error) {
	return t.pathTo(t.TipID(), "leaf points to missing entry %s")
}

func Splice(path []Entry) ([]Entry, error) {
	// Each cut refers to the context visible when that compaction was made,
	// not to the raw chronological log. Slicing the raw log at the newest cut
	// resurrects previous summaries and can drop tails retained by them.
	out := make([]Entry, 0, len(path))
	for _, e := range path {
		if e.Type != EntryCompaction {
			out = append(out, e)
			continue
		}
		firstIdx := -1
		for i := len(out) - 1; e.FirstKeptEntryID != "" && i >= 0; i-- {
			if out[i].ID == e.FirstKeptEntryID {
				firstIdx = i
				break
			}
		}
		if firstIdx < 0 {
			return nil, fmt.Errorf("compaction %s: kept entry %q is missing from prior visible context; original history remains on disk", e.ID, e.FirstKeptEntryID)
		}
		kept := out[firstIdx:]
		next := make([]Entry, 1, len(kept)+1)
		next[0] = e
		out = append(next, kept...)
	}
	return out, nil
}

func ContextEntries(tr *Transcript) ([]Entry, error) {
	path, err := tr.PathToLeaf()
	if err != nil {
		return nil, err
	}
	return Splice(path)
}

func ValidateEntry(e *Entry) error {
	if !knownTypes[e.Type] {
		return fmt.Errorf("unknown entry type %q", e.Type)
	}
	switch e.Type {
	case EntryMessage:
		if e.Message == nil {
			return errors.New("message entry without payload")
		}
	case EntryCustomMessage:
		if e.CustomType == "" {
			return errors.New("custom_message entry without customType")
		}
	case EntryCompaction:
		if e.FirstKeptEntryID == "" {
			return errors.New("compaction entry without firstKeptEntryId")
		}
	default:
	}
	return nil
}

type SessionMeta struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Timestamp string `json:"timestamp"`
	CWD       string `json:"cwd"`
	Model     string `json:"model,omitempty"`
}

// ErrUnsaved requires explicit recovery before more work can use this session.
var ErrUnsaved = errors.New("turn not safely saved")

type Store struct {
	Dir     string
	mu      sync.RWMutex
	unsaved map[string]error
}

// Unsaved is shared by every caller, including direct settings and CLI turns.
// Restoring write permissions does not establish whether a failed flush saved
// an entry and its leaf; never clear this guard just because a retry can write.
func (s *Store) Unsaved(id string) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.unsaved[id]
}

// UnsavedErrors reports failures even when no service event channel was opened.
func (s *Store) UnsavedErrors() error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var errs []error
	for id, err := range s.unsaved {
		errs = append(errs, fmt.Errorf("session %s: %w", id, err))
	}
	return errors.Join(errs...)
}

func NewStore(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("could not create sessions directory %s: %w", dir, err)
	}
	return &Store{Dir: dir}, nil
}

// Lock the sessions directory inode because a header rewrite replaces the
// transcript inode. Appends can proceed together; a rewrite or deletion must
// exclude them from before opening the transcript until the mutation finishes.
// Closing this independently opened descriptor releases its flock.
func (s *Store) lockDirectory(operation int) (*os.File, error) {
	dir, err := os.Open(s.Dir)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(dir.Fd()), operation)
		if err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		dir.Close()
		return nil, fmt.Errorf("could not lock sessions directory: %w", err)
	}
	return dir, nil
}

// LockSession leases the active branch for a complete operation. Its inode is
// independent of the transcript, which a header rewrite can replace. Keep the
// sidecar after release (and deletion) so every contender locks the same inode.
func (s *Store) LockSession(id string) (func(), error) {
	path, err := s.file(id)
	if err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("could not open session lease: %w", err)
	}
	for {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		lock.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errors.New("conversation is busy in another operation; try again when it finishes")
		}
		return nil, fmt.Errorf("could not acquire session lease: %w", err)
	}
	return func() { _ = lock.Close() }, nil
}

func (s *Store) file(id string) (string, error) {
	if id == "" || strings.ContainsRune(id, '/') || strings.ContainsRune(id, filepath.Separator) || strings.Contains(id, "..") {
		return "", errors.New("invalid session id")
	}
	return filepath.Join(s.Dir, id+".jsonl"), nil
}

func (s *Store) Create(cwd, title string, model ...string) (*SessionMeta, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	selectedModel := ""
	if len(model) > 0 {
		selectedModel = model[0]
	}
	h := SessionHeader{
		Type: "session", Version: FormatVersion,
		ID: NewID(), Timestamp: Now(), CWD: cwd, Title: TruncateTitle(title), Model: selectedModel,
	}
	path, err := s.file(h.ID)
	if err != nil {
		return nil, err
	}
	line, err := json.Marshal(h)
	if err != nil {
		return nil, err
	}
	if len(line)+1 > maxRecordBytes {
		return nil, errors.New("session header exceeds 64 MiB record limit")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("could not create session file: %w", err)
	}
	defer f.Close()
	if _, err := f.Write(append(line, '\n')); err != nil {
		return nil, fmt.Errorf("could not write session header: %w", err)
	}
	if err := f.Sync(); err != nil {
		return nil, fmt.Errorf("could not flush session header: %w", err)
	}
	return &SessionMeta{ID: h.ID, Title: h.Title, Timestamp: h.Timestamp, CWD: h.CWD, Model: h.Model}, nil
}

func (s *Store) Append(sessionID string, e Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.append(sessionID, e)
}

// AppendToBranch writes an entry and its leaf marker as one locked batch.
// Readers never observe an appended message with the previous active leaf.
// Any write/flush error is still an uncertain save and must stop continuation.
func (s *Store) AppendToBranch(sessionID string, e Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e.ID == "" || e.Type == EntryLeaf {
		return errors.New("branch append requires a non-leaf entry with an id")
	}
	return s.appendEntries(sessionID, []Entry{e, {Type: EntryLeaf, ID: NewID(), TargetID: e.ID}})
}

func (s *Store) append(sessionID string, e Entry) error {
	return s.appendEntries(sessionID, []Entry{e})
}

func (s *Store) appendEntries(sessionID string, entries []Entry) (err error) {
	if err := s.unsaved[sessionID]; err != nil {
		return err
	}
	var data []byte
	for _, e := range entries {
		e.Timestamp = Now()
		if err := ValidateEntry(&e); err != nil {
			return fmt.Errorf("refusing to append invalid entry: %w", err)
		}
		line, err := json.Marshal(e)
		if err != nil {
			return fmt.Errorf("could not encode entry: %w", err)
		}
		if len(line)+1 > maxRecordBytes {
			return errors.New("refusing to append entry exceeding 64 MiB record limit")
		}
		data = append(data, line...)
		data = append(data, '\n')
	}
	path, err := s.file(sessionID)
	if err != nil {
		return err
	}
	lock, err := s.lockDirectory(syscall.LOCK_SH)
	if err != nil {
		return err
	}
	defer lock.Close()
	f, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("could not open session %s: %w", sessionID, err)
	}
	defer f.Close()
	// ScanLines accepts a complete final record without LF. Preserve
	// that record by including its separator in the same append.
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Size() == 0 {
		return errors.New("cannot append to a session without a header")
	}
	var last [1]byte
	if _, err := f.ReadAt(last[:], info.Size()-1); err != nil {
		return fmt.Errorf("could not check session record boundary: %w", err)
	}
	if last[0] != '\n' {
		data = append([]byte{'\n'}, data...)
	}
	// Only a write, flush or close failure can leave this batch in doubt.
	defer func() {
		if err != nil {
			err = fmt.Errorf("%w: %w", ErrUnsaved, err)
			if s.unsaved == nil {
				s.unsaved = map[string]error{}
			}
			s.unsaved[sessionID] = err
		}
	}()
	if _, err := f.Write(data); err != nil {
		return fmt.Errorf("could not append entry: %w", err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("could not flush entry: %w", err)
	}
	return f.Close()
}

func (s *Store) SetLeaf(sessionID, entryID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.append(sessionID, Entry{Type: EntryLeaf, ID: NewID(), TargetID: entryID})
}

func (s *Store) Load(id string) (*Transcript, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	path, err := s.file(id)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("no session with id %s", id)
		}
		return nil, fmt.Errorf("could not read session %s: %w", id, err)
	}
	tr, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("session %s is corrupt: %w", id, err)
	}
	if tr.Header.ID != id {
		return nil, fmt.Errorf("session %q is corrupt: header id does not match filename", id)
	}
	return tr, nil
}

func (s *Store) List() ([]SessionMeta, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	matches, err := filepath.Glob(filepath.Join(s.Dir, "*.jsonl"))
	if err != nil {
		return nil, err
	}
	out := make([]SessionMeta, 0, len(matches))
	var problems []error
	for _, p := range matches {
		f, err := os.Open(p)
		if err != nil {
			problems = append(problems, fmt.Errorf("could not list session %q: %w", filepath.Base(p), err))
			continue
		}
		var h SessionHeader
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 4096), maxRecordBytes)
		id := strings.TrimSuffix(filepath.Base(p), ".jsonl")
		err = errors.New("missing session header")
		for sc.Scan() {
			if len(bytes.TrimSpace(sc.Bytes())) == 0 {
				continue
			}
			if _, err = s.file(id); err == nil {
				h, err = parseHeader(sc.Bytes(), id)
			}
			break
		}
		if sc.Err() != nil {
			err = sc.Err()
		}
		f.Close()
		if err != nil {
			problems = append(problems, fmt.Errorf("could not list session %q: %w", filepath.Base(p), err))
			continue
		}
		out = append(out, SessionMeta{ID: h.ID, Title: h.Title, Timestamp: h.Timestamp, CWD: h.CWD, Model: h.Model})
	}
	// RFC3339Nano omits trailing zeros, so lexical order can reverse
	// same-second records. Leave unparseable legacy dates at the end.
	times := make(map[string]time.Time, len(out))
	for _, meta := range out {
		times[meta.Timestamp], _ = time.Parse(time.RFC3339Nano, meta.Timestamp)
	}
	sort.SliceStable(out, func(i, j int) bool {
		return times[out[i].Timestamp].After(times[out[j].Timestamp])
	})
	return out, errors.Join(problems...)
}

func (s *Store) Latest() (*SessionMeta, error) {
	list, err := s.List()
	if len(list) == 0 {
		return nil, errors.Join(errors.New("no sessions exist yet"), err)
	}
	for i, meta := range list {
		tr, loadErr := s.Load(meta.ID)
		if loadErr == nil {
			_, loadErr = ContextEntries(tr)
		}
		if loadErr == nil {
			return &list[i], err
		}
		err = errors.Join(err, fmt.Errorf("skipping %s: %w", meta.ID, loadErr))
	}
	return nil, errors.Join(err, errors.New("no readable sessions"))
}

func (s *Store) Delete(id string) error {
	unlock, err := s.LockSession(id)
	if err != nil {
		return err
	}
	defer unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	path, err := s.file(id)
	if err != nil {
		return err
	}
	lock, err := s.lockDirectory(syscall.LOCK_EX)
	if err != nil {
		return err
	}
	defer lock.Close()
	err = os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("no session with id %s", id)
	}
	return err
}

func (s *Store) Rename(id, title string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rewriteHeader(id, func(h *SessionHeader) { h.Title = TruncateTitle(title) })
}

// SetCWD records the one-time working-directory migration for sessions created
// before cwd became part of the durable session header.
func (s *Store) SetCWD(id, cwd string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rewriteHeader(id, func(h *SessionHeader) { h.CWD = cwd })
}

func (s *Store) rewriteHeader(id string, mutate func(*SessionHeader)) error {
	if err := s.unsaved[id]; err != nil {
		return err
	}
	path, err := s.file(id)
	if err != nil {
		return err
	}
	lock, err := s.lockDirectory(syscall.LOCK_EX)
	if err != nil {
		return err
	}
	defer lock.Close()
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("could not read session %s: %w", id, err)
	}
	line, rest, _ := bytes.Cut(data, []byte{'\n'})
	for len(bytes.TrimSpace(line)) == 0 && len(rest) > 0 {
		line, rest, _ = bytes.Cut(rest, []byte{'\n'})
	}
	h, err := parseHeader(line, id)
	if err != nil {
		return fmt.Errorf("session %s is corrupt: %w", id, err)
	}
	mutate(&h)
	headerLine, err := json.Marshal(h)
	if err != nil {
		return err
	}
	if len(headerLine)+1 > maxRecordBytes {
		return errors.New("session header exceeds 64 MiB record limit")
	}
	out, err := os.CreateTemp(filepath.Dir(path), ".arken-header-*")
	if err != nil {
		return err
	}
	tmp := out.Name()
	defer os.Remove(tmp)
	defer out.Close()
	if _, err := out.Write(append(headerLine, '\n')); err != nil {
		return err
	}
	if _, err := out.Write(rest); err != nil {
		return err
	}
	if err := out.Sync(); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
