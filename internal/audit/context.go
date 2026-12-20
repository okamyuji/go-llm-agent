package audit

import (
	"context"
	"regexp"
	"strconv"
)

type sessionIDKey struct{}

// sessionIDPattern WAL のディレクトリ名と Iggy の topic 名に使うため、パス区切りや制御文字を許さない
var sessionIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// WithSessionID セッション ID を ctx に載せる
func WithSessionID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, sessionIDKey{}, id)
}

// SessionIDFrom ctx からセッション ID を取り出す。無ければ空文字
func SessionIDFrom(ctx context.Context) string {
	v, _ := ctx.Value(sessionIDKey{}).(string)
	return v
}

// validSessionID WAL のディレクトリ名と Iggy の topic 名に使えるか。
// Iggy は u32 として読める名前を数値 ID とみなす（iggy_common 0.12.0 の Identifier::from_str）ため、
// "7" のような ID は別の topic を指してしまう。u32 に収まる数字だけの ID は使わない
func validSessionID(id string) bool {
	if !sessionIDPattern.MatchString(id) {
		return false
	}
	_, err := strconv.ParseUint(id, 10, 32)
	return err != nil
}

// NormalizeSessionID 規則に合わない ID を run-<runID> に置き換える。第 2 戻り値は置き換えたか
func NormalizeSessionID(id, runID string) (string, bool) {
	if validSessionID(id) {
		return id, false
	}
	return "run-" + runID, true
}
