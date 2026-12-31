package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func mkMsg(id, parent, role, text string) Entry {
	return Entry{
		Type: EntryMessage, ID: id, ParentID: parent,
		Message: &MessagePayload{Role: role, Text: text},
	}
}

func ids(es []Entry) []string {
	out := make([]string, len(es))
	for i, e := range es {
		out[i] = e.ID
	}
	return out
}

func eq(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("length mismatch: got %v want %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("mismatch at %d: got %v want %v", i, got, want)
		}
	}
}

func TestPathToLeafLinear(t *testing.T) {
	a := mkMsg("a", "", "user", "hi")
	b := mkMsg("b", "a", "assistant", "hello")
	c := mkMsg("c", "b", "user", "bye")
	tr := &Transcript{Header: SessionHeader{ID: "s"}, Entries: []Entry{a, b, c}, LeafID: "c"}
	path, err := tr.PathToLeaf()
	if err != nil {
		t.Fatal(err)
	}
	eq(t, ids(path), []string{"a", "b", "c"})
}

func TestPathToLeafBranchSwitch(t *testing.T) {
	a := mkMsg("a", "", "user", "hi")
	b := mkMsg("b", "a", "assistant", "one")
	c := mkMsg("c", "a", "assistant", "two")
	tr := &Transcript{Header: SessionHeader{ID: "s"}, Entries: []Entry{a, b, c}, LeafID: "c"}
	path, err := tr.PathToLeaf()
	if err != nil {
		t.Fatal(err)
	}
	eq(t, ids(path), []string{"a", "c"})
	tr.LeafID = "b"
	path, _ = tr.PathToLeaf()
	eq(t, ids(path), []string{"a", "b"})
}

func TestExplicitEmptyLeafMeansBeforeTheFirstEntry(t *testing.T) {
	a := mkMsg("a", "", "user", "hi")
	tr := &Transcript{
		Header: SessionHeader{ID: "s"}, Entries: []Entry{a},
		LeafID: "", HasLeaf: true,
	}
	path, err := tr.PathToLeaf()
	if err != nil {
		t.Fatal(err)
	}
	if len(path) != 0 || tr.TipID() != "" {
		t.Fatalf("explicit empty leaf fell back to the last entry: %+v", path)
	}
}

func TestTreeWalkRejectsMissingPointers(t *testing.T) {
	tr := &Transcript{Entries: []Entry{{Type: EntryMessage, ID: "child", ParentID: "missing", Message: &MessagePayload{Role: "user", Text: "x"}}}, LeafID: "child", HasLeaf: true}
	if _, err := tr.PathToLeaf(); err == nil {
		t.Fatal("missing parent was silently treated as a root")
	}
	tr.LeafID = "absent"
	if _, err := tr.PathToLeaf(); err == nil {
		t.Fatal("missing leaf target was silently treated as an empty session")
	}
	if _, err := tr.PathTo("absent"); err == nil {
		t.Fatal("missing branch target was silently accepted")
	}
}

func TestSpliceBasic(t *testing.T) {
	m1 := mkMsg("m1", "", "user", "old one")
	m2 := mkMsg("m2", "m1", "assistant", "old two")
	m3 := mkMsg("m3", "m2", "user", "kept three")
	cp := Entry{Type: EntryCompaction, ID: "cp1", ParentID: "m3",
		Summary: "the old stuff happened", FirstKeptEntryID: "m3"}
	m4 := mkMsg("m4", "cp1", "assistant", "after")
	path := []Entry{m1, m2, m3, cp, m4}
	got, err := Splice(path)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, ids(got), []string{"cp1", "m3", "m4"})
	if got[0].Summary != "the old stuff happened" {
		t.Fatal("compaction summary lost")
	}
}

func TestSpliceRejectsMissingPointer(t *testing.T) {
	m1 := mkMsg("m1", "", "user", "x")
	cp := Entry{Type: EntryCompaction, ID: "cp1", ParentID: "m1",
		Summary: "sum", FirstKeptEntryID: "vanished"}
	m2 := mkMsg("m2", "cp1", "assistant", "y")
	path := []Entry{m1, cp, m2}
	for _, pointer := range []string{"", "vanished", "m2"} {
		path[1].FirstKeptEntryID = pointer
		got, err := Splice(path)
		if err == nil || got != nil {
			t.Fatalf("bad pointer %q silently narrowed context: %v", pointer, got)
		}
		tr := &Transcript{Entries: path, LeafID: "m2"}
		if _, err := ContextEntries(tr); err == nil {
			t.Fatal("context discarded corruption error")
		}
		original, err := tr.PathToLeaf()
		if err != nil {
			t.Fatal(err)
		}
		eq(t, ids(original), []string{"m1", "cp1", "m2"})
	}
}

func TestSpliceNestedCompactionsVisibleAsSummaries(t *testing.T) {
	m1 := mkMsg("m1", "", "user", "ancient")
	cp1 := Entry{Type: EntryCompaction, ID: "cp1", ParentID: "m1", Summary: "first summary", FirstKeptEntryID: "m1"}
	m2 := mkMsg("m2", "cp1", "user", "middle")
	cp2 := Entry{Type: EntryCompaction, ID: "cp2", ParentID: "m2", Summary: "second summary", FirstKeptEntryID: "cp1"}
	m3 := mkMsg("m3", "cp2", "assistant", "recent")
	path := []Entry{m1, cp1, m2, cp2, m3}
	got, err := Splice(path)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, ids(got), []string{"cp2", "cp1", "m1", "m2", "m3"})
}

func TestRepeatedCompactionDoesNotResurrectEarlierSummary(t *testing.T) {
	path := []Entry{
		mkMsg("old", "", "user", "summarized"),
		mkMsg("kept", "old", "user", "kept"),
		{Type: EntryCompaction, ID: "cp1", ParentID: "kept", Summary: "old brief", FirstKeptEntryID: "kept"},
		mkMsg("next", "cp1", "user", "next"),
		{Type: EntryCompaction, ID: "cp2", ParentID: "next", Summary: "new brief", FirstKeptEntryID: "kept"},
	}
	got, err := Splice(path)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, ids(got), []string{"cp2", "kept", "next"})
	// The historical path remains unchanged for export and branch navigation.
	eq(t, ids(path), []string{"old", "kept", "cp1", "next", "cp2"})
	// Existing on disk is insufficient: a newer cut cannot retain something
	// already removed from the provider's context by an earlier cut.
	path[4].FirstKeptEntryID = "old"
	if _, err := Splice(path); err == nil {
		t.Fatal("accepted a previously discarded kept entry")
	}
}

func TestRoundTripParseAppend(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	meta, err := st.Create("/tmp/work", "test session", "provider/chosen")
	if err != nil {
		t.Fatal(err)
	}
	u := mkMsg(NewID(), "", "user", "question")
	if err := st.Append(meta.ID, u); err != nil {
		t.Fatal(err)
	}
	a := mkMsg(NewID(), u.ID, "assistant", "answer")
	a.RawResponse = []byte(`{"provider":"openrouter"}`)
	if err := st.Append(meta.ID, a); err != nil {
		t.Fatal(err)
	}
	if err := st.SetLeaf(meta.ID, a.ID); err != nil {
		t.Fatal(err)
	}
	tr, err := st.Load(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if tr.Header.Title != "test session" || tr.Header.Model != "provider/chosen" || tr.LeafID != a.ID {
		t.Fatalf("header/leaf mismatch: %+v leaf=%s", tr.Header, tr.LeafID)
	}
	if len(tr.Entries) != 2 {
		t.Fatalf("want 2 entries, got %d", len(tr.Entries))
	}
	if string(tr.Entries[1].RawResponse) != `{"provider":"openrouter"}` {
		t.Fatal("rawResponse not preserved verbatim")
	}
	list, err := st.List()
	if err != nil || len(list) != 1 || list[0].Title != "test session" || list[0].Model != "provider/chosen" {
		t.Fatalf("list broken: %+v err=%v", list, err)
	}
	if err := st.Rename(meta.ID, "renamed"); err != nil {
		t.Fatal(err)
	}
	tr, _ = st.Load(meta.ID)
	if tr.Header.Title != "renamed" || len(tr.Entries) != 2 {
		t.Fatal("rename damaged entries or title")
	}
	if err := st.SetCWD(meta.ID, "/tmp/migrated"); err != nil {
		t.Fatal(err)
	}
	tr, _ = st.Load(meta.ID)
	if tr.Header.CWD != "/tmp/migrated" || len(tr.Entries) != 2 {
		t.Fatal("cwd migration damaged entries or header")
	}
	if err := st.Delete(meta.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Load(meta.ID); err == nil {
		t.Fatal("deleted session still loads")
	}
}

func TestStoreRejectsInvalidSessionIDs(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "../escape", "a/b", "..", "sub/../x"} {
		if _, err := st.Load(bad); err == nil || !strings.Contains(err.Error(), "invalid session id") {
			t.Fatalf("Load(%q) must reject invalid ids: %v", bad, err)
		}
		if err := st.Append(bad, Entry{Type: EntryMessage, Message: &MessagePayload{Role: "user", Text: "x"}}); err == nil {
			t.Fatalf("Append(%q) must reject invalid ids", bad)
		}
	}
}

func TestTreeWalkPreservesPointerErrors(t *testing.T) {
	for _, tc := range []struct {
		name             string
		entries          []Entry
		leaf             string
		pathErr, leafErr string
	}{
		{name: "empty"},
		{name: "missing tip", leaf: "absent", pathErr: "no entry absent", leafErr: "leaf points to missing entry absent"},
		{name: "missing parent", entries: []Entry{{ID: "child", ParentID: "absent"}}, leaf: "child", pathErr: "entry child has missing parent absent", leafErr: "entry child has missing parent absent"},
		{name: "cycle", entries: []Entry{{ID: "a", ParentID: "b"}, {ID: "b", ParentID: "a"}}, leaf: "a", pathErr: "session tree contains a cycle", leafErr: "session tree contains a cycle"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := &Transcript{Entries: tc.entries, LeafID: tc.leaf, HasLeaf: true}
			for _, call := range []struct {
				run  func() ([]Entry, error)
				want string
			}{
				{func() ([]Entry, error) { return tr.PathTo(tc.leaf) }, tc.pathErr},
				{tr.PathToLeaf, tc.leafErr},
			} {
				_, err := call.run()
				got := ""
				if err != nil {
					got = err.Error()
				}
				if got != call.want {
					t.Fatalf("error = %q, want %q", got, call.want)
				}
			}
		})
	}
}

// A resumed branch must rank its own model, not the last model change in file
// order. Repeated use must not consume another slot, even after reopening.
func TestRecentModelsUsesBranchHistoryAcrossRestarts(t *testing.T) {
	dir := t.TempDir()
	fixture := `{"type":"session","id":"recent","model":"vendor/a","timestamp":"2026-10-01T00:00:00Z"}
{"type":"message","id":"a","timestamp":"2026-10-01T01:00:00Z"}
{"type":"model_change","id":"b","parentId":"a","model":"vendor/b","timestamp":"2026-10-01T02:00:00Z"}
{"type":"model_change","id":"c","parentId":"b","model":"vendor/c","timestamp":"2026-10-01T03:00:00Z"}
{"type":"message","id":"resumed","parentId":"a","timestamp":"2026-10-01T04:00:00Z"}
{"type":"label","id":"label","parentId":"b","timestamp":"2026-10-01T05:00:00Z"}
{"type":"leaf","id":"leaf","targetId":"b","timestamp":"2026-10-01T06:00:00Z"}
`
	if err := os.WriteFile(filepath.Join(dir, "recent.jsonl"), []byte(fixture), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	recent, skipped := store.RecentModels("fallback")
	if skipped != 0 {
		t.Fatal("unexpected unreadable history")
	}
	eq(t, recent, []string{"vendor/a", "vendor/c", "vendor/b"})
}

func TestTitlesStayBoundedAndLegacyHeadersRemainListed(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	meta, err := st.Create("", strings.Repeat("界", 70000))
	if err != nil {
		t.Fatal(err)
	}
	if len([]rune(meta.Title)) != 50 {
		t.Fatal("unbounded create title")
	}
	if err := st.Rename(meta.ID, strings.Repeat("  á\n\v\f\u2028\u2029", 70000)); err != nil {
		t.Fatal(err)
	}
	tr, err := st.Load(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if tr.Header.Title != strings.Repeat("á ", 24)+"á" {
		t.Fatalf("rename did not collapse whitespace within the title limit: %q", tr.Header.Title)
	}
	// Old files can have long titles. Listing uses the same record bound as
	// loading, so it must still show those files rather than silently omit them.
	tr.Header.Title = strings.Repeat("x", 70000)
	raw, err := json.Marshal(tr.Header)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(st.Dir, meta.ID+".jsonl")
	if err := os.WriteFile(path, append(raw, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	list, err := st.List()
	if err != nil || len(list) != 1 || list[0].ID != meta.ID {
		t.Fatalf("legacy session hidden: %v %v", list, err)
	}
	if err := os.WriteFile(path, []byte("invalid header\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = st.List(); err == nil {
		t.Fatal("invalid header silently omitted")
	}
}

func TestOversizedEntryCannotMakeSessionUnreadable(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	meta, err := st.Create("", "bounded")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(st.Dir, meta.ID+".jsonl")
	before, _ := os.ReadFile(path)
	// JSON expands each NUL to six bytes; the encoded limit is the relevant one.
	entry := mkMsg("large", "", "toolResult", strings.Repeat("\x00", maxRecordBytes/6+1))
	if err := st.AppendToBranch(meta.ID, entry); err == nil {
		t.Fatal("oversized JSON record persisted")
	}
	if err := st.Unsaved(meta.ID); err != nil {
		t.Fatalf("pre-write rejection marked the session unsaved: %v", err)
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Fatal("refused batch changed the session")
	}
	if _, err := st.Load(meta.ID); err != nil {
		t.Fatal(err)
	}
}

func TestListKeepsHealthySessionsWhenAnotherHeaderIsDamaged(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	good, err := st.Create("", "healthy conversation")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(st.Dir, "broken.jsonl"), []byte(`{"type":"session","id":`), 0600); err != nil {
		t.Fatal(err)
	}
	list, warning := st.List()
	if len(list) != 1 || list[0].ID != good.ID || warning == nil {
		t.Fatalf("healthy session hidden or damage silent: %v %v", list, warning)
	}
	latest, warning := st.Latest()
	if latest == nil || latest.ID != good.ID || warning == nil {
		t.Fatalf("latest discarded partial results or warning: %v %v", latest, warning)
	}
}

// flock is tied to the open file description, so a second descriptor in this
// process conflicts with the first exactly as another Arken process would.
// A header rewrite renames a new inode over the session path; an append that
// slips into that window is silently lost with the old inode.
func TestDirectoryLockSerializesAppendAndHeaderRewrite(t *testing.T) {
	writer, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	meta, err := writer.Create("", "lock fixture")
	if err != nil {
		t.Fatal(err)
	}

	held, err := writer.lockDirectory(syscall.LOCK_EX)
	if err != nil {
		t.Fatal(err)
	}
	appended := make(chan error, 1)
	go func() {
		appended <- writer.Append(meta.ID, mkMsg("late", "", "user", "late entry"))
	}()
	select {
	case err := <-appended:
		t.Fatalf("append ignored the exclusive directory lock: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	held.Close()
	select {
	case err := <-appended:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("append did not resume after the lock was released")
	}
	tr, err := writer.Load(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range tr.Entries {
		if e.ID == "late" {
			found = true
		}
	}
	if !found {
		t.Fatal("append was lost behind the header rewrite")
	}

	// The reverse direction: a header rewrite must wait for shared appenders.
	shared, err := writer.lockDirectory(syscall.LOCK_SH)
	if err != nil {
		t.Fatal(err)
	}
	renamed := make(chan error, 1)
	go func() {
		renamed <- writer.Rename(meta.ID, "renamed while appending")
	}()
	select {
	case err := <-renamed:
		t.Fatalf("header rewrite ignored the shared appender lock: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	shared.Close()
	select {
	case err := <-renamed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("header rewrite did not resume after the lock was released")
	}
	tr, err = writer.Load(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if tr.Header.Title != "renamed while appending" {
		t.Fatalf("title after rewrite = %q", tr.Header.Title)
	}
}

func TestLatestFractionalSecondsAndHeaderWithoutNewline(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for id, stamp := range map[string]string{"later": ".11Z", "earlier": ".1Z", "whole": "Z", "legacy": "bad"} {
		b, err := json.Marshal(SessionHeader{ID: id, Type: "session", Timestamp: "2026-01-01T10:00:07" + stamp})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(st.Dir, id+".jsonl"), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	meta, err := st.Latest()
	if err != nil || meta.ID != "later" {
		t.Fatalf("wrong newest session: %v %v", meta, err)
	}
	if err := st.Rename(meta.ID, "updated"); err != nil {
		t.Fatal(err)
	}
	tr, err := st.Load(meta.ID)
	if err != nil || tr.Header.Title != "updated" {
		t.Fatalf("header rewrite: %v %v", tr, err)
	}
}

func TestRetryAfterPreWriteFailure(t *testing.T) {
	st, _ := NewStore(t.TempDir())
	meta, _ := st.Create("", "retry")
	path := filepath.Join(st.Dir, meta.ID+".jsonl")
	if err := os.Rename(path, path+".offline"); err != nil {
		t.Fatal(err)
	}
	e := mkMsg("turn", "", "user", "retry")
	if err := st.AppendToBranch(meta.ID, e); err == nil {
		t.Fatal("missing file accepted")
	}
	if err := os.Rename(path+".offline", path); err != nil {
		t.Fatal(err)
	}
	if err := st.AppendToBranch(meta.ID, e); err != nil {
		t.Fatal(err)
	}
}

func TestSessionReadBoundaries(t *testing.T) {
	st, _ := NewStore(t.TempDir())
	meta, _ := st.Create("", "healthy")
	path := filepath.Join(st.Dir, meta.ID+".jsonl")
	header, _ := os.ReadFile(path)
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(name, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(path, "\n  \n"+string(header))
	if list, err := st.List(); err != nil || len(list) != 1 {
		t.Errorf("leading blanks: %v", err)
	}
	if err := st.Rename(meta.ID, "updated"); err != nil {
		t.Error(err)
	}
	write(path, string(header)+`{"type":"message","id":"broken","message":null}`)
	if _, err := st.Load(meta.ID); err == nil {
		t.Error("accepted missing message")
	}
	write(path, string(header))
	write(filepath.Join(st.Dir, "copy.jsonl"), string(header))
	if list, err := st.List(); len(list) != 1 || err == nil {
		t.Error("copy aliased original")
	}
	bad, _ := st.Create("", "newer")
	if err := st.AppendToBranch(bad.ID, Entry{Type: EntryCompaction, ID: "cut", FirstKeptEntryID: "missing"}); err != nil {
		t.Fatal(err)
	}
	if got, err := st.Latest(); got == nil || got.ID != meta.ID || err == nil {
		t.Errorf("bad cut selected: %v, %v", got, err)
	}
}
