package session

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestAccountingDoesNotSelectImplicitLegacyLeaf(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	meta, err := st.Create(t.TempDir(), "legacy leaf")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Append(meta.ID, mkMsg("answer", "", "assistant", "preserve this leaf")); err != nil {
		t.Fatal(err)
	}
	if err := st.Append(meta.ID, Entry{Type: EntryProviderUsage, ID: "usage", ParentID: "answer"}); err != nil {
		t.Fatal(err)
	}
	tr, err := st.Load(meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if tr.TipID() != "answer" {
		t.Fatalf("non-conversation accounting selected the active leaf: %s", tr.TipID())
	}
	path, err := tr.PathToLeaf()
	if err != nil || len(path) != 1 || path[0].ID != "answer" {
		t.Fatalf("accounting entered the active path: %+v %v", path, err)
	}
}

func TestHeaderRenamePreservesHistoryAndDoesNotFollowHelperSymlink(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	meta, err := st.Create(t.TempDir(), "before")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AppendToBranch(meta.ID, mkMsg("first", "", "user", "original text")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(st.Dir, meta.ID+".jsonl")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(t.TempDir(), "unrelated.txt")
	if err := os.WriteFile(victim, []byte("preserve unrelated content"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, path+".tmp"); err != nil {
		t.Fatal(err)
	}
	if err := st.Rename(meta.ID, "after"); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before[bytes.IndexByte(before, '\n')+1:], after[bytes.IndexByte(after, '\n')+1:]) {
		t.Fatal("renaming rewrote conversation entries")
	}
	data, err := os.ReadFile(victim)
	if err != nil || string(data) != "preserve unrelated content" {
		t.Fatal("header rewrite followed a pre-existing helper symlink")
	}
	tr, err := st.Load(meta.ID)
	if err != nil || tr.Header.Title != "after" || tr.TipID() != "first" {
		t.Fatalf("rename damaged session: %+v %v", tr, err)
	}
}

func TestAppendAfterUnterminatedRecord(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	meta, err := st.Create(t.TempDir(), "no final newline")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AppendToBranch(meta.ID, mkMsg("first", "", "user", "keep")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(st.Dir, meta.ID+".jsonl")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, int64(len(before)-1)); err != nil {
		t.Fatal(err)
	}
	if err := st.AppendToBranch(meta.ID, mkMsg("next", "first", "assistant", "reply")); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.HasPrefix(after, before) {
		t.Fatal("original records or separator lost")
	}
	tr, err := st.Load(meta.ID)
	if err != nil || tr.TipID() != "next" {
		t.Fatalf("cannot reopen appended branch: %v", err)
	}
}

func TestInvalidBranchAppendDoesNotPartiallyWriteOrMoveLeaf(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	meta, err := st.Create(t.TempDir(), "append")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AppendToBranch(meta.ID, mkMsg("first", "", "user", "keep")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(st.Dir, meta.ID+".jsonl")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	bad := mkMsg("bad", "first", "assistant", "invalid replay")
	bad.RawResponse = []byte("not json")
	if err := st.AppendToBranch(meta.ID, bad); err == nil {
		t.Fatal("invalid batch accepted")
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("invalid batch changed the session file")
	}
}
