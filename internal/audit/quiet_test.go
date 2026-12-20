package audit

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
)

// captureLog 既定の slog を差し替え、出た行を返す関数を返す。global を書き換えるので並行に走らせない
func captureLog(t *testing.T) func() string {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return buf.String
}

// 監査サーバーが止まっている間、送信の失敗を毎回出すと REPL の画面が警告で埋まる。
// 止まった時と戻った時に 1 回ずつだけ出す
func TestSendNoticeLogsOncePerOutage(t *testing.T) {
	logs := captureLog(t)
	var n sendNotice
	down := errors.New("connection refused")
	for _, err := range []error{down, down, down, nil, nil, down} {
		n.observe(err)
	}
	out := logs()
	if got := strings.Count(out, "level=WARN"); got != 2 {
		t.Fatalf("WARN lines = %d, want 2 (one per outage):\n%s", got, out)
	}
	if got := strings.Count(out, "level=INFO"); got != 1 {
		t.Fatalf("INFO lines = %d, want 1 (recovery):\n%s", got, out)
	}
}

func TestScanDeadRunsWarnsOnceForAllFailures(t *testing.T) {
	logs := captureLog(t)
	dir := t.TempDir()
	for _, run := range []string{"r0", "r1", "r2"} {
		w, _ := openWAL(dir, "s1", run)
		ev := newTestEvent(KindUsage)
		ev.SessionID, ev.RunID = "s1", run
		_, _ = w.Append(ev)
		_ = os.WriteFile(lockPath(dir, run), nil, 0o600)
	}
	s := &sender{dir: dir, runID: "live", client: newIggyClient("http://127.0.0.1:1", "pat", "agent-audit", "0")}
	s.scanDeadRuns(context.Background())
	out := logs()
	if strings.Count(out, "level=WARN") != 1 || !strings.Contains(out, "failed=3") {
		t.Fatalf("want one WARN with failed=3:\n%s", out)
	}
}

func TestScanDeadRunsSilentWithoutDeadRuns(t *testing.T) {
	logs := captureLog(t)
	s := &sender{dir: t.TempDir(), runID: "live", client: newIggyClient("http://127.0.0.1:1", "pat", "agent-audit", "0")}
	s.scanDeadRuns(context.Background())
	if out := logs(); out != "" {
		t.Fatalf("no dead runs must be silent:\n%s", out)
	}
}

// セッション ID を渡さない agent run は普通の使い方なので、毎回の警告は出さない。渡した ID が規則に合わない時だけ出す
func TestSessionForWarnsOnlyForInvalidID(t *testing.T) {
	logs := captureLog(t)
	e := NewEmitter(Options{WALDir: t.TempDir(), PAT: "p"})
	e.sessionFor(context.Background())
	if out := logs(); out != "" {
		t.Fatalf("missing session id must be silent:\n%s", out)
	}
	e.sessionFor(WithSessionID(context.Background(), "abc"))
	if out := logs(); out != "" {
		t.Fatalf("valid session id must be silent:\n%s", out)
	}
	e.sessionFor(WithSessionID(context.Background(), "../x"))
	if got := strings.Count(logs(), "level=WARN"); got != 1 {
		t.Fatalf("invalid session id must warn once, got %d", got)
	}
}
