package handler

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestListOmitsReplyBodies(t *testing.T) {
	var row map[string]any
	if err := json.Unmarshal([]byte(`{"events":[{"detail":{"upstream_replies":[{"text":"private"}]}},{"detail":{"upstream_replies":[]}},{"message":"old"}]}`), &row); err != nil {
		t.Fatal(err)
	}
	omitImageReplies(row)
	data, _ := json.Marshal(row)
	if strings.Contains(string(data), "private") || !strings.Contains(string(data), `"upstream_replies":null`) || !strings.Contains(string(data), `"upstream_replies":[]`) {
		t.Fatal(string(data))
	}
}
