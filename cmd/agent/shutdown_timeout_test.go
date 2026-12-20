package main

import (
	"context"
	"testing"
	"time"
)

// 終了の猶予はサブコマンドが終わってから数える。起動時から数えると、猶予より長い REPL や
// 画像付きの run では終了処理に入った時点で期限が切れ、監査の最終送信を待たずに諦める
func TestRunWithShutdownGivesFullGraceAfterLongRun(t *testing.T) {
	prevTimeout, prevTel, prevEmitter := shutdownTimeout, shutdownTelemetry, auditEmitter
	t.Cleanup(func() { shutdownTimeout, shutdownTelemetry, auditEmitter = prevTimeout, prevTel, prevEmitter })
	shutdownTimeout = 50 * time.Millisecond
	auditEmitter = nil
	var ctxErr error
	called := false
	shutdownTelemetry = func(ctx context.Context) error {
		called = true
		ctxErr = ctx.Err()
		return nil
	}

	code := runWithShutdown(func() int {
		time.Sleep(4 * shutdownTimeout)
		return 7
	})

	if code != 7 {
		t.Fatalf("exit code = %d, want 7", code)
	}
	if !called {
		t.Fatal("shutdownTelemetry was not called")
	}
	if ctxErr != nil {
		t.Fatalf("shutdown context already done after a long run: %v", ctxErr)
	}
}

// 監査の最終送信は数秒かかることがあるので、既定の猶予は 5 秒を保つ
func TestRunWithShutdownDefaultGraceIsFiveSeconds(t *testing.T) {
	prevTel, prevEmitter := shutdownTelemetry, auditEmitter
	t.Cleanup(func() { shutdownTelemetry, auditEmitter = prevTel, prevEmitter })
	auditEmitter = nil
	var left time.Duration
	shutdownTelemetry = func(ctx context.Context) error {
		deadline, _ := ctx.Deadline()
		left = time.Until(deadline)
		return nil
	}

	runWithShutdown(func() int { return 0 })

	if left < 4*time.Second || left > 5*time.Second {
		t.Fatalf("shutdown grace left = %v, want about 5s", left)
	}
}
