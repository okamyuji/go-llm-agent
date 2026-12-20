package llm

import "context"

// ChatRequest LLM への問い合わせ
type ChatRequest struct {
	Model       string
	Messages    []Message
	Tools       []ToolSpec
	ToolChoice  *ToolChoice
	Temperature *float64
	MaxTokens   *int
}

// ToolChoice ツール呼び出しの強制度を表す
// Mode は "auto" / "required" / "none" / "tool" のいずれかを取り、
// Mode=="tool" のとき Name に具体的なツール名を指定する
type ToolChoice struct {
	Mode string
	Name string
}

// ChatResponse 同期応答
type ChatResponse struct {
	Message      Message
	Usage        Usage
	FinishReason string
}

// StreamEvent ストリーム 1 イベント
// ToolCalls は並列ツール呼び出し用の複数 ToolCall を表現する。
// ToolCall は後方互換のための単数フィールドで、新規 provider は ToolCalls を使う
type StreamEvent struct {
	DeltaText string
	ToolCall  *ToolCall
	ToolCalls []ToolCall
	Usage     *Usage
	Finish    string
	Err       error
}

// ChatStream ストリームの読み口
type ChatStream interface {
	Recv() (StreamEvent, bool)
	Close() error
}

// Provider LLM プロバイダー実装が満たすインターフェース
type Provider interface {
	Name() string
	Chat(ctx context.Context, req ChatRequest) (*ChatResponse, error)
	Stream(ctx context.Context, req ChatRequest) (ChatStream, error)
}

// StreamOptions OpenAI 互換 API の stream_options。OpenAI と llama-server (b13489 以降) は
// include_usage が無いとストリームで usage を返さない。stream が false のときに送ると OpenAI は 400 を返す
type StreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

// UsageStreamOptions ストリームのときだけ usage を求める stream_options を返す
func UsageStreamOptions(stream bool) *StreamOptions {
	if !stream {
		return nil
	}
	return &StreamOptions{IncludeUsage: true}
}
