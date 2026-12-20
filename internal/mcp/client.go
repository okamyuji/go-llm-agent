// Package mcp Model Context Protocol の最小クライアント
// stdio 経由で JSON-RPC を交換し、tools/list と tools/call を発行する
// 12 番設計書 MVP として SSE は未実装で、stdio のみサポートする
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// validateMCPCommand mcp.servers.<name>.command[0] が許容パス形式かを検査する
// 受け付けるのは絶対パスのみで、かつ「正規化前のパスに .. が含まれていない」ことも要件にする
// filepath.Clean は "/opt/srv/../bin/sh" を "/opt/bin/sh" に畳んでしまい traversal 意図を
// 検知できなくなる。そこで Clean に頼らず元のパスに .. セグメントが無いことを直接確認する
// PATH 経由の任意コマンド実行 (例: "node") と path traversal (例: "/opt/srv/../bin/sh") を共に防ぐ
func validateMCPCommand(path string) error {
	if path == "" {
		return errors.New("mcp: command[0] is empty")
	}
	if !filepath.IsAbs(path) {
		return fmt.Errorf("mcp: command[0] must be an absolute path, got %q", path)
	}
	// Clean 前の入力に .. セグメントが含まれていれば拒否する
	if hasDotDotSegment(path) {
		return fmt.Errorf("mcp: command[0] must not contain .. segments, got %q", path)
	}
	return nil
}

// hasDotDotSegment cleaned パスに ".." セグメントが含まれるかを判定する
// strings.SplitSeq + slices.Contains は短いシーケンス操作向けの簡潔形
func hasDotDotSegment(p string) bool {
	return slices.Contains(slices.Collect(strings.SplitSeq(p, string(filepath.Separator))), "..")
}

// ToolInfo discovery 結果に現れるツール 1 件
type ToolInfo struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

// CallResult tools/call の戻り値
type CallResult struct {
	Content string
	IsError bool
}

// Client MCP の最小 JSON-RPC クライアント
// closed フラグは ctx キャンセルまたは Close() 後に true となり、call() で書き込み前に確認する
type Client struct {
	cmd    *exec.Cmd
	in     io.WriteCloser
	out    *bufio.Scanner
	mu     sync.Mutex
	closed bool
	nextID atomic.Int64
}

// ErrClientClosed 既に閉じられたクライアントに対する call で返るエラー
var ErrClientClosed = errors.New("mcp: client is closed")

// NewStdioClient stdio transport の Client を起動する
// command の最初の要素を exec し、stdin/stdout を JSON-RPC line として使う
// command[0] は絶対パスのみ許容する (PATH 解決による任意コマンド実行を防ぐ)
// 加えて filepath.Clean 後の path に .. セグメントが含まれていないことも保証する
func NewStdioClient(ctx context.Context, command []string) (*Client, error) {
	if len(command) == 0 {
		return nil, errors.New("mcp: command is empty")
	}
	if err := validateMCPCommand(command[0]); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, command[0], command[1:]...)
	// stderr が読み取られないとパイプバッファが満杯になり子プロセスがハングする
	// MCP サーバ側のログを失わないよう親プロセスの stderr に流す
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("mcp stdin: %w", err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("mcp stdout: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("mcp start: %w", err)
	}
	sc := bufio.NewScanner(out)
	// 大きな tools/list 応答（多数の tool スキーマ）に耐えるため、初期 64KiB から
	// 最大 16MiB まで自動拡張する設定にする
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	return &Client{cmd: cmd, in: in, out: sc}, nil
}

// closeWaitTimeout cmd.Wait() を諦めて Kill にエスカレートするまでの猶予
// MCP サーバが stdin EOF を無視するケースで shutdown 経路をハングさせない
const closeWaitTimeout = 5 * time.Second

// Close stdin を閉じて子プロセスを終了させる
// stdin.Close と cmd.Wait のエラーを errors.Join で集約して返す
// closed フラグを true にしてから ctx キャンセルや併走 call() が pipe に書き込まないようにする
// cmd.Wait() が closeWaitTimeout 以内に戻らない場合は Process.Kill() を呼び、
// 子プロセスのハングが Close() を無限にブロックしないようにする
func (c *Client) Close() error {
	c.mu.Lock()
	c.closed = true
	in := c.in
	c.in = nil
	c.mu.Unlock()
	var errs []error
	if in != nil {
		if err := in.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if c.cmd != nil {
		done := make(chan error, 1)
		go func() { done <- c.cmd.Wait() }()
		select {
		case err := <-done:
			if err != nil {
				errs = append(errs, err)
			}
		case <-time.After(closeWaitTimeout):
			if c.cmd.Process != nil {
				_ = c.cmd.Process.Kill()
			}
			if err := <-done; err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// rpcRequest JSON-RPC 2.0 リクエスト
// ID は仕様上 string / number / null のいずれもとり得るため json.RawMessage で保持する
// 自身が送出する ID は連番の整数を Marshal したリテラルになるが、相手サーバが
// (互換性のため) 文字列で返してくるケースでも unmarshal に失敗しない設計にする
type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// rpcResponse JSON-RPC 2.0 レスポンス
// ID は仕様上 string / number / null のいずれもとり得るため json.RawMessage で保持し、
// リクエスト送信時に保持したバイト列と bytes.Equal で照合する
type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// rpcError JSON-RPC エラー本体
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// call JSON-RPC を 1 往復する
// 並列呼び出しは mu で直列化する。実用は十分なシリアル化粒度。
// ctx 経由のキャンセルは I/O ブロック中の中断を実現するため、リクエスト送信前と
// 応答受信を別 goroutine で待つことで実現する。MVP 範囲のシンプルな実装
func (c *Client) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// 既に Close() または ctx キャンセル経由で stdin が閉じられている場合は早期返却し、
	// nil パイプへの書き込みによる panic を防ぐ
	if c.closed || c.in == nil {
		return nil, ErrClientClosed
	}
	idRaw, err := c.writeRequest(method, params)
	if err != nil {
		return nil, err
	}
	raw, err := c.waitLine(ctx)
	if err != nil {
		return nil, err
	}
	var resp rpcResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("mcp unmarshal: %w", err)
	}
	// JSON 表現として完全一致しているかで照合する
	// (空白差を吸収するため json.Compact を介す方法もあるが、自身で Marshal した値と
	//  サーバが返す値の照合は同一エンコーダ前提で十分機能する)
	if !bytes.Equal(resp.ID, idRaw) {
		return nil, fmt.Errorf("mcp: response id mismatch want=%s got=%s", idRaw, resp.ID)
	}
	if resp.Error != nil {
		return nil, fmt.Errorf("mcp error %d: %s", resp.Error.Code, resp.Error.Message)
	}
	return resp.Result, nil
}

// writeRequest JSON-RPC の要求を 1 行で書き込み、応答との照合に使う ID を返す。呼び出し側が c.mu を保持する
func (c *Client) writeRequest(method string, params any) (json.RawMessage, error) {
	id := c.nextID.Add(1)
	// 仕様 (JSON-RPC 2.0 §4.2) 上 ID は string / number / null のいずれもとり得るため
	// 数値リテラルとして Marshal した RawMessage を保持し、応答との照合に使う
	idRaw, err := json.Marshal(id)
	if err != nil {
		return nil, fmt.Errorf("mcp marshal id: %w", err)
	}
	var p json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return nil, fmt.Errorf("mcp marshal params: %w", err)
		}
		p = b
	}
	req := rpcRequest{JSONRPC: "2.0", ID: idRaw, Method: method, Params: p}
	b, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("mcp marshal: %w", err)
	}
	if _, err := c.in.Write(append(b, '\n')); err != nil {
		return nil, fmt.Errorf("mcp write: %w", err)
	}
	return idRaw, nil
}

// waitLine 応答を 1 行待つ。ctx が先に終われば stdin を閉じて子プロセスを止める。呼び出し側が c.mu を保持する
func (c *Client) waitLine(ctx context.Context) ([]byte, error) {
	type scanResult struct {
		ok  bool
		err error
		raw []byte
	}
	rch := make(chan scanResult, 1)
	go func() {
		if c.out.Scan() {
			// Scanner の内部バッファは次回 Scan で上書きされるためコピーする
			line := append([]byte(nil), c.out.Bytes()...)
			rch <- scanResult{ok: true, raw: line}
			return
		}
		rch <- scanResult{ok: false, err: c.out.Err()}
	}()
	var sr scanResult
	select {
	case <-ctx.Done():
		// ctx キャンセル時は scanner goroutine がブロックしたままになる
		// stdin を閉じて子プロセスを EOF 終了させ、Scan の戻りを促してから
		// rch を回収することで goroutine leak を防ぐ
		// 以降の call() は closed フラグ確認で ErrClientClosed を返すよう設計してある
		// 関数冒頭の c.mu.Lock() を defer で保持しているため、ここで c.in / c.closed を
		// 書き換える操作は Close() および他の call() と race しない
		if c.in != nil {
			_ = c.in.Close()
			c.in = nil
		}
		c.closed = true
		// stdout が閉じられず Scan が戻らないケースで cancellation 経路が無限にブロックする事故を防ぐ
		// closeWaitTimeout 以内に rch が戻らなければ Process.Kill() で goroutine を確実に回収する
		select {
		case <-rch:
		case <-time.After(closeWaitTimeout):
			if c.cmd != nil && c.cmd.Process != nil {
				_ = c.cmd.Process.Kill()
			}
			<-rch
		}
		return nil, ctx.Err()
	case sr = <-rch:
	}
	if !sr.ok {
		if sr.err != nil {
			return nil, fmt.Errorf("mcp read: %w", sr.err)
		}
		return nil, errors.New("mcp: server closed connection")
	}
	return sr.raw, nil
}

// ListTools tools/list を呼び ToolInfo の配列を返す
func (c *Client) ListTools(ctx context.Context) ([]ToolInfo, error) {
	res, err := c.call(ctx, "tools/list", nil)
	if err != nil {
		return nil, err
	}
	tools, err := decodeToolList(res)
	if err != nil {
		return nil, fmt.Errorf("mcp tools/list: %w", err)
	}
	return tools, nil
}

// decodeToolList MCP の ListToolsResult を読む。仕様で必須の tools と各ツールの name が無い応答はエラーにする
func decodeToolList(raw []byte) ([]ToolInfo, error) {
	var body struct {
		Tools *[]ToolInfo `json:"tools"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, err
	}
	if body.Tools == nil {
		return nil, errors.New("result has no tools")
	}
	for _, t := range *body.Tools {
		if t.Name == "" {
			return nil, errors.New("tool has no name")
		}
	}
	return *body.Tools, nil
}

// Call tools/call を呼ぶ
func (c *Client) Call(ctx context.Context, name string, args json.RawMessage) (CallResult, error) {
	params := struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}{Name: name, Arguments: args}
	res, err := c.call(ctx, "tools/call", params)
	if err != nil {
		return CallResult{}, err
	}
	r, err := decodeCallResult(res)
	if err != nil {
		return CallResult{}, fmt.Errorf("mcp tools/call: %w", err)
	}
	return r, nil
}

// decodeCallResult MCP の CallToolResult を CallResult に直す。content は content block の配列で、
// text は改行でつなぎ、text 以外は種類（image は MIME タイプも）を 1 行で残す
func decodeCallResult(raw []byte) (CallResult, error) {
	var r struct {
		Content *[]struct {
			Type     string  `json:"type"`
			Text     *string `json:"text"`
			MimeType string  `json:"mimeType"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return CallResult{}, err
	}
	if r.Content == nil {
		return CallResult{}, errors.New("result has no content")
	}
	parts := make([]string, 0, len(*r.Content))
	for _, b := range *r.Content {
		switch {
		case b.Type == "":
			return CallResult{}, errors.New("content block has no type")
		case b.Type == "text":
			if b.Text == nil {
				return CallResult{}, errors.New("text content block has no text")
			}
			parts = append(parts, *b.Text)
		case b.MimeType != "":
			parts = append(parts, fmt.Sprintf("[%s: %s]", b.Type, b.MimeType))
		default:
			parts = append(parts, "["+b.Type+"]")
		}
	}
	return CallResult{Content: strings.Join(parts, "\n"), IsError: r.IsError}, nil
}
