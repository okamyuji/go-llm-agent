package mcp

import (
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"testing"

	"go.uber.org/goleak"
)

// TestMain パッケージ全テスト終了時に goroutine リークを検証する
// ctx キャンセル時の scanner goroutine が正しく回収されることを担保する
func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}

func buildEchoServer(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "echo")
	cmd := exec.CommandContext(t.Context(), "go", "build", "-o", bin, "../../tests/e2e/fixtures/mcp_echo_server")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build echo server: %v\n%s", err, out)
	}
	return bin
}

func TestClient_ListAndCall(t *testing.T) {
	bin := buildEchoServer(t)
	ctx := context.Background()
	c, err := NewStdioClient(ctx, []string{bin})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()

	tools, err := c.ListTools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 1 || tools[0].Name != "echo" {
		t.Fatalf("expected echo tool, got %+v", tools)
	}

	res, err := c.Call(ctx, "echo", json.RawMessage(`{"msg":"hi"}`))
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("isError true: %s", res.Content)
	}
	if want := `echo: {"msg":"hi"}`; res.Content != want {
		t.Errorf("content = %q want %q", res.Content, want)
	}
}

func TestClient_UnknownMethodReturnsError(t *testing.T) {
	bin := buildEchoServer(t)
	ctx := context.Background()
	c, err := NewStdioClient(ctx, []string{bin})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if _, err := c.call(context.Background(), "nonexistent/method", nil); err == nil {
		t.Fatal("expected error from unknown method")
	}
}

func TestNewStdioClient_EmptyCommandErrors(t *testing.T) {
	t.Parallel()
	if _, err := NewStdioClient(context.Background(), nil); err == nil {
		t.Fatal("expected error for empty command")
	}
}

// TestNewStdioClient_RejectsBareName PATH 解決による任意コマンド実行を防ぐため
// 単純な実行ファイル名 (例: "node") を拒否することを確認する
func TestNewStdioClient_RejectsBareName(t *testing.T) {
	t.Parallel()
	if _, err := NewStdioClient(context.Background(), []string{"node"}); err == nil {
		t.Fatal("bare command name must be rejected")
	}
	if _, err := NewStdioClient(context.Background(), []string{"some-tool"}); err == nil {
		t.Fatal("bare command name must be rejected")
	}
	// ./ ../ で始まる相対パスも明示的に拒否することを担保する
	if _, err := NewStdioClient(context.Background(), []string{"./local-bin"}); err == nil {
		t.Fatal("./relative path must be rejected (absolute only)")
	}
	if _, err := NewStdioClient(context.Background(), []string{"../up"}); err == nil {
		t.Fatal("../relative path must be rejected (absolute only)")
	}
}

// TestNewStdioClient_RejectsDotDotInAbsolutePath 絶対パスでも .. セグメントを含むものは
// path traversal の余地があるため拒否する
func TestNewStdioClient_RejectsDotDotInAbsolutePath(t *testing.T) {
	t.Parallel()
	if _, err := NewStdioClient(context.Background(), []string{"/opt/srv/../bin/sh"}); err == nil {
		t.Fatal("absolute path containing .. must be rejected")
	}
}

// TestDecodeCallResult は MCP 仕様の CallToolResult.content（content block の配列）を 1 本の文字列に直すことを検証する。
// text 以外の block は落とさずに種類を残す。黙って落とすと、モデルは受け取っていない内容について答える。
func TestDecodeCallResult(t *testing.T) {
	cases := []struct {
		name, raw, want string
		isError         bool
	}{
		{"single text", `{"content":[{"type":"text","text":"hi"}]}`, "hi", false},
		{"texts joined by newline", `{"content":[{"type":"text","text":"a"},{"type":"text","text":"b"}],"isError":true}`, "a\nb", true},
		{"image keeps its mime type", `{"content":[{"type":"text","text":"see"},{"type":"image","data":"AAAA","mimeType":"image/png"}]}`, "see\n[image: image/png]", false},
		{"other block keeps its type", `{"content":[{"type":"resource_link","uri":"file:///x"}]}`, "[resource_link]", false},
		{"empty content", `{"content":[]}`, "", false},
		{"empty text is still text", `{"content":[{"type":"text","text":""}]}`, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := decodeCallResult([]byte(tc.raw))
			if err != nil {
				t.Fatal(err)
			}
			if got.Content != tc.want || got.IsError != tc.isError {
				t.Fatalf("got %+v, want content %q isError %v", got, tc.want, tc.isError)
			}
		})
	}
	if _, err := decodeCallResult([]byte(`{"content":"not an array"}`)); err == nil {
		t.Fatal("content that is not a block array must be an error")
	}
	for _, raw := range []string{
		`{"content":[{"text":"dropped"}]}`,
		`{"content":[{"mimeType":"image/png"}]}`,
		`{}`,
		`{"content":null}`,
		`{"content":[{"type":"text"}]}`,
		`{"content":[{"type":"text","text":null}]}`,
	} {
		if _, err := decodeCallResult([]byte(raw)); err == nil {
			t.Fatalf("malformed result must be an error: %s", raw)
		}
	}
}

// TestDecodeToolList MCP 仕様で必須の tools と各ツールの name が無い応答を拒否することを検証する
func TestDecodeToolList(t *testing.T) {
	got, err := decodeToolList([]byte(`{"tools":[{"name":"echo"}]}`))
	if err != nil || len(got) != 1 || got[0].Name != "echo" {
		t.Fatalf("got %+v, %v", got, err)
	}
	if got, err := decodeToolList([]byte(`{"tools":[]}`)); err != nil || len(got) != 0 {
		t.Fatalf("empty tools must be accepted: %+v, %v", got, err)
	}
	for _, raw := range []string{`{}`, `{"tools":null}`, `{"tools":[{}]}`, `{"tools":"x"}`} {
		if _, err := decodeToolList([]byte(raw)); err == nil {
			t.Fatalf("must be an error: %s", raw)
		}
	}
}
