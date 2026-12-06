package workspace

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/tapirtests/assistant/internal/generation"
)

func workspaceFixture(t *testing.T, rules []byte) (*Store, generation.Pair, generation.Pair) {
	t.Helper()
	store, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	base := generation.Pair{Project: []byte("{\"case\": \"existing\"}\n"), Rules: rules}
	candidate := generation.Pair{
		Project: []byte("{\"case\": \"new\"}\n"),
		Rules:   []byte("{\"linked\": \"new\"}\n"),
	}
	writeFixture(t, store, projectName, base.Project)
	if base.Rules != nil {
		writeFixture(t, store, rulesName, base.Rules)
	}
	return store, base, candidate
}

func writeFixture(t *testing.T, store *Store, name string, value []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(store.dir, name), value, 0600); err != nil {
		t.Fatal(err)
	}
}

func requirePair(t *testing.T, store *Store, want generation.Pair) {
	t.Helper()
	got, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if Revision(got) != Revision(want) {
		t.Fatalf("got project %q and rules %q, want %q and %q", got.Project, got.Rules, want.Project, want.Rules)
	}
}

func TestApplyCreatesRulesAndIsIdempotent(t *testing.T) {
	store, base, candidate := workspaceFixture(t, nil)
	requirePair(t, store, base)
	if Revision(base) == Revision(generation.Pair{Project: base.Project, Rules: []byte{}}) {
		t.Fatal("a missing file must differ from an empty file")
	}
	for i := 0; i < 2; i++ {
		if err := store.Apply(base, candidate); err != nil {
			t.Fatal(err)
		}
		requirePair(t, store, candidate)
	}
}

func TestApplyDeclinesExternalEdit(t *testing.T) {
	store, base, candidate := workspaceFixture(t, nil)
	edited := generation.Pair{Project: base.Project, Rules: []byte("manual rules edit")}
	writeFixture(t, store, rulesName, edited.Rules)
	if err := store.Apply(base, candidate); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected a conflict, got %v", err)
	}
	requirePair(t, store, edited)
}

func TestApplyRecoversInterruptedPair(t *testing.T) {
	store, base, candidate := workspaceFixture(t, nil)
	interruption := errors.New("stop after project write")
	store.afterFile = func(name string) error {
		if name != projectName {
			t.Fatalf("first write targeted %s", name)
		}
		return interruption
	}
	if err := store.Apply(base, candidate); !errors.Is(err, interruption) {
		t.Fatalf("expected interrupted apply, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(store.dir, rulesName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rules changed before restart, stat returned %v", err)
	}
	reopened, err := New(store.dir)
	if err != nil {
		t.Fatal(err)
	}
	requirePair(t, reopened, candidate)
	if err := reopened.Apply(base, candidate); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(store.dir, journalName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected journal cleanup, got %v", err)
	}
}

func TestRecoveryPreservesExternalEditAfterInterruption(t *testing.T) {
	store, base, candidate := workspaceFixture(t, []byte("{\"linked\": \"existing\"}\n"))
	interruption := errors.New("stop after project write")
	store.afterFile = func(string) error { return interruption }
	if err := store.Apply(base, candidate); !errors.Is(err, interruption) {
		t.Fatalf("expected interrupted apply, got %v", err)
	}
	edited := generation.Pair{Project: base.Project, Rules: []byte("{\"manuallyEdited\": true}\n")}
	writeFixture(t, store, rulesName, edited.Rules)
	reopened, err := New(store.dir)
	if err != nil {
		t.Fatal(err)
	}
	requirePair(t, reopened, edited)
	if err := reopened.Apply(base, candidate); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected stale proposal to conflict, got %v", err)
	}
}

func TestApplySerializesStores(t *testing.T) {
	store, base, first := workspaceFixture(t, nil)
	other, err := New(store.dir)
	if err != nil {
		t.Fatal(err)
	}
	second := generation.Pair{Project: []byte("second project"), Rules: []byte("second rules")}
	type result struct {
		pair generation.Pair
		err  error
	}
	results := make(chan result, 2)
	go func() { results <- result{first, store.Apply(base, first)} }()
	go func() { results <- result{second, other.Apply(base, second)} }()
	winner, loser := <-results, <-results
	if winner.err != nil {
		winner, loser = loser, winner
	}
	if winner.err != nil || !errors.Is(loser.err, ErrConflict) {
		t.Fatalf("expected one successful apply and one conflict, got %v and %v", winner.err, loser.err)
	}
	requirePair(t, store, winner.pair)
}

func TestDiffRendersBothFiles(t *testing.T) {
	_, base, candidate := workspaceFixture(t, nil)
	got, err := Diff(base, candidate)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"--- a/tapir.json\n+++ b/tapir.json\n@@ ",
		"-{\"case\": \"existing\"}",
		"+{\"case\": \"new\"}",
		"--- /dev/null\n+++ b/tapir.rules.json\n@@ ",
		"+{\"linked\": \"new\"}",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("diff lacks %q:\n%s", want, got)
		}
	}
	noChange, err := Diff(base, base)
	if err != nil || noChange != "" {
		t.Errorf("unchanged revisions produced %q, %v", noChange, err)
	}
}

func TestReadRejectsOversizedFiles(t *testing.T) {
	for name, size := range map[string]int64{projectName: maxWorkspaceFileSize, rulesName: maxWorkspaceFileSize, journalName: maxJournalFileSize} {
		t.Run(name, func(t *testing.T) {
			store, _, _ := workspaceFixture(t, nil)
			file, err := os.Create(filepath.Join(store.dir, name))
			if err != nil {
				t.Fatal(err)
			}
			if err := file.Truncate(size + 1); err != nil {
				file.Close()
				t.Fatal(err)
			}
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := store.Read(); err == nil || !strings.Contains(err.Error(), name+" exceeds") {
				t.Fatalf("expected size error, got %v", err)
			}
		})
	}
}

func TestApplyRejectsOversizedCandidate(t *testing.T) {
	store, base, candidate := workspaceFixture(t, nil)
	candidate.Rules = make([]byte, maxWorkspaceFileSize+1)
	if err := store.Apply(base, candidate); err == nil || !strings.Contains(err.Error(), rulesName+" exceeds") {
		t.Fatalf("expected size error, got %v", err)
	}
	requirePair(t, store, base)
}

func TestReadRejectsFIFOWithoutOpeningWriter(t *testing.T) {
	store, _, _ := workspaceFixture(t, nil)
	if err := syscall.Mkfifo(filepath.Join(store.dir, rulesName), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Read(); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("expected file type error, got %v", err)
	}
}
