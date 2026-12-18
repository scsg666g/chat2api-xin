package upstream

import (
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestSlowConversationStillCompletes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		trace := (&OpenAIBackendAPI{}).TrackConversation()
		r, w := io.Pipe()
		defer r.Close()
		defer w.Close()
		body := trace.stream(r)
		go func() {
			defer w.Close()
			time.Sleep(2 * time.Second)
			io.WriteString(w, ": heartbeat\n\n")
			time.Sleep(97 * time.Second)
			io.WriteString(w, "data: {\"conversation_id\":\"sample\"}\n\ndata: [DONE]\n\n")
		}()
		if trace.Snapshot().LastData != 0 {
			t.Fatal("headers must not count as body data")
		}
		go func() {
			time.Sleep(65 * time.Second)
			s := trace.Snapshot()
			if s.FirstData-s.Started != 2000 || s.LastData != s.FirstData {
				t.Errorf("idle interval did not preserve last transport activity: %+v", s)
			}
		}()
		id, _, err := readConversationSSEWithMessage(body, nil, false, true)
		s := trace.Snapshot()
		if err != nil || id != "sample" || s.LastData-s.Started != 99000 {
			t.Fatalf("late response lost: %q %v %+v", id, err, s)
		}
	})
}

func TestConversationTraceOptional(t *testing.T) {
	var trace *ConversationTrace
	trace.phase("prepare")
	body := strings.NewReader("untouched")
	if trace.stream(body) != body {
		t.Fatal("untracked calls must use the original body")
	}
}
