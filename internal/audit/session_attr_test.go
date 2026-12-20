package audit

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/okamyuji/go-llm-agent/internal/llm"
)

// 数字の ID は topic 名にできないので WAL と topic は run-<runID> にまとめるが、
// 本文の session_id は元の値を残す。残さないと同じプロセスで扱った別々のセッションを監査記録から見分けられない
func TestNumericSessionIDsKeepAttributionInEventBody(t *testing.T) {
	dir := t.TempDir()
	fi := newFakeIggy(t)
	e := NewEmitter(Options{WALDir: dir, IggyURL: fi.srv.URL, PAT: "p"})
	for _, id := range []string{"7", "8"} {
		e.Usage(WithSessionID(context.Background(), id), "llamacpp", "m", llm.Usage{InputTokens: 1})
	}
	_ = e.Shutdown(context.Background())

	var got []string
	for _, ev := range readAllEvents(t, dir) {
		got = append(got, ev.SessionID)
	}
	slices.Sort(got)
	if !slices.Equal(got, []string{"7", "8"}) {
		t.Fatalf("event session_id = %v, want [7 8]", got)
	}
	for _, id := range []string{"7", "8"} {
		if _, err := os.Stat(filepath.Join(dir, id)); !os.IsNotExist(err) {
			t.Fatalf("WAL directory %q must not exist, Iggy would read it as a numeric topic ID", id)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "run-"+e.RunID())); err != nil {
		t.Fatalf("WAL must go to the run fallback: %v", err)
	}
}
