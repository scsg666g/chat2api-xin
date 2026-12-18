package upstream

import (
	"io"
	"sync"
	"time"
)

// ConversationTrace belongs to one attempt. Only timestamps and fixed phase
// names cross into the monitor; never retain stream bytes or log each chunk.
type ConversationTrace struct {
	// The calling goroutine reads this only after StartConversation returns.
	// Snapshot deliberately excludes it.
	reply ImageReplyText
	mu    sync.Mutex
	state ConversationState
}

func (t *ConversationTrace) ImageReply() ImageReplyText { return t.reply }

type ConversationState struct {
	Started      int64  `json:"started"`
	Phase        string `json:"phase"`
	PhaseStarted int64  `json:"phase_started"`
	FirstData    int64  `json:"first_data,omitempty"`
	LastData     int64  `json:"last_data,omitempty"`
}

func (u *OpenAIBackendAPI) TrackConversation() *ConversationTrace {
	now := time.Now().UnixMilli()
	u.trace = &ConversationTrace{state: ConversationState{Started: now, Phase: "准备上游连接", PhaseStarted: now}}
	return u.trace
}

func (t *ConversationTrace) Snapshot() ConversationState {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.state
}

func (t *ConversationTrace) phase(name string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.state.Phase, t.state.PhaseStarted = name, time.Now().UnixMilli()
}

// Observe the response body before SSE parsing: heartbeats and partial events
// indicate transport activity even when no assistant text has been emitted.
func (t *ConversationTrace) stream(body io.Reader) io.Reader {
	if t == nil {
		return body
	}
	t.phase("等待首个数据包")
	return io.TeeReader(body, t)
}

func (t *ConversationTrace) Write(data []byte) (int, error) {
	if len(data) == 0 {
		return 0, nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now().UnixMilli()
	if t.state.FirstData == 0 {
		t.state.Phase, t.state.PhaseStarted = "接收上游数据", now
		t.state.FirstData = now
	}
	t.state.LastData = now
	return len(data), nil
}
