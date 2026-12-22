package upstream

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestTextWaitRequiresConsecutiveObservations(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const helper = `{"author":{"role":"tool","name":"search"},"status":"finished_successfully"}`
		m := &probeTransport{statuses: []int{200, 200, 503, 200, 200, 200, 200}}
		p := (&OpenAIBackendAPI{baseURL: "https://test.invalid", proxy: m}).ImageProbe("test")
		first := strings.Replace(imageTurnText, "description", "private", 1)
		second := strings.Replace(first, "answer", "replacement", 1)
		changed := strings.Replace(second, "private", "private-other", 1)
		for i, msg := range []string{first, second, second, second, changed, changed, imageTurnRunning} {
			time.Sleep(time.Second)
			m.body = imageSnapshot(helper, msg)
			if ids, err := p.Check(t.Context(), true); (err != nil) != (i == 2) || len(ids) != 0 || p.FinalReply().Text != "" {
				t.Fatal(i, ids, err)
			}
			d := map[string]any{}
			p.AddDiagnostics(d)
			b, _ := json.Marshal(d)
			if strings.Contains(string(b), "private") || strings.Contains(string(b), "replacement") ||
				(i < 5 && d["text_wait_reads"] != nil) ||
				(i >= 5 && (d["text_wait_reads"] != 2 || d["text_wait_ms"] != int64(1000))) {
				t.Fatalf("unexpected diagnostic at read %d: %s", i, b)
			}
		}
	})
}

func TestImageDiagnosticsPrivacyAndRecovery(t *testing.T) {
	m := &probeTransport{statuses: []int{200, 200, 200, 503, 200}}
	p := (&OpenAIBackendAPI{baseURL: "https://test.invalid", proxy: m}).ImageProbe("test")
	for _, v := range []string{"private-value", "private-value", "private-other"} {
		m.body = `{"async_status":"` + v + `","messages":[` + imageTurnResult + `,` + imageTurnUser + `,{"author":{"role":"tool","name":"image_gen"},"status":"private-status","content":{"parts":[{"content_type":"image_asset_pointer","asset_pointer":"sediment://private-asset"}]}}]}`
		if ids, err := p.Check(t.Context(), true); err != nil || len(ids) > 0 || !p.ImageActive() || p.ImageProcessing() {
			t.Fatal(ids, err)
		}
	}
	if _, err := p.Check(t.Context(), true); err == nil {
		t.Fatal("expected transport failure")
	}
	d := map[string]any{"error_code": "image_poll_timeout"}
	p.AddDiagnostics(d)
	b, err := json.Marshal(d)
	if err != nil || strings.Contains(string(b), "private") || d["async_changes"] != 1 || d["last_message_role"] != "tool" || d["image_pointer_seen"] != true || d["image_generation_marker"] != false {
		t.Fatalf("unsafe or stale diagnostics: %s", b)
	}
	m.body = imageSnapshot(imageTurnUser, imageTurnResult)
	if ids, err := p.Check(t.Context(), true); err != nil || len(ids) != 1 || ids[0] != "new" {
		t.Fatal(ids, err)
	}
	recovered := map[string]any{}
	p.AddDiagnostics(recovered)
	if recovered["async_first_unknown"] != d["async_first_unknown"] || recovered["async_type"] != "missing" || recovered["async_changes"] != 2 || recovered["image_generation_marker"] != true {
		t.Fatal(recovered)
	}
}

func TestImageDiagnosticsStatusTypes(t *testing.T) {
	for _, tc := range []struct{ raw, kind, label string }{
		{`true`, "boolean", "true"}, {`"true"`, "string", "true"}, {`1`, "number", "1"},
		{`{"status":"processing","extra":"private"}`, "object", "status=processing"},
		{`["private"]`, "array", "已隐藏"}, {`"waiting"`, "string", "waiting"},
	} {
		m := &probeTransport{statuses: []int{200}, body: `{"async_status":` + tc.raw + `,"messages":[` + imageTurnUser + `]}`}
		p := (&OpenAIBackendAPI{baseURL: "https://test.invalid", proxy: m}).ImageProbe("test")
		if ids, err := p.Check(t.Context(), true); err != nil || len(ids) > 0 || !p.ImageActive() || p.ImageProcessing() {
			t.Fatal(tc, ids, err)
		}
		d := map[string]any{"error_code": "image_poll_timeout"}
		p.AddDiagnostics(d)
		if d["async_type"] != tc.kind || d["async_value"] != tc.label || d["image_pointer_seen"] != false || d["async_changes"] != 0 {
			t.Fatal(tc, d)
		}
	}
}

func TestImageDiagnosticsOrdinaryTurnAndRefusal(t *testing.T) {
	m := &probeTransport{statuses: []int{200, 200}, body: imageSnapshot(imageTurnResult)}
	api := &OpenAIBackendAPI{baseURL: "https://test.invalid", proxy: m}
	p := api.ImageProbe("first")
	if ids, err := p.Check(t.Context(), true); err != nil || len(ids) != 1 {
		t.Fatal(ids, err)
	}
	d := map[string]any{}
	p.AddDiagnostics(d)
	if len(d) != 2 || d["async_path"] != "missing:未提供" || d["async_changes"] != 0 {
		t.Fatal("ordinary success should only log its compact trace", d)
	}
	d = map[string]any{}
	m.body = `{"async_status":"waiting","error":{"code":"content_policy_violation"}}`
	p = api.ImageProbe("second")
	if _, err := p.Check(t.Context(), true); !errors.Is(err, ErrImagePolicy) {
		t.Fatal(err)
	}
	p.AddDiagnostics(d)
	if d["async_changes"] != 0 || d["async_first_unknown"] != "string: waiting" {
		t.Fatal(d)
	}
}

func TestNumericFourTrace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := &probeTransport{statuses: []int{200, 200, 200, 503, 200, 200}}
		p := (&OpenAIBackendAPI{baseURL: "https://test.invalid", proxy: m}).ImageProbe("trace")
		for i, s := range []string{"3", "4", "4", "4", "4", "completed"} {
			if i > 0 {
				time.Sleep(time.Second)
			}
			m.body = `{"async_status":` + s + `,"messages":[` + imageTurnUser + `]}`
			if s == "completed" {
				m.body = `{"async_status":"completed","messages":[` + imageTurnUser + `,` + imageTurnResult + `]}`
			}
			ids, err := p.Check(t.Context(), true)
			if (err != nil) != (i == 3) || (len(ids) > 0) != (i == 5) {
				t.Fatalf("step %d: %v %v", i, ids, err)
			}
		}
		d := map[string]any{}
		p.AddDiagnostics(d)
		if d["async_path"] != "number:3 → number:4 → string:completed" || d["async_changes"] != 2 || d["async_4_reads"] != 3 || d["async_4_first_ms"] != int64(1000) || d["async_4_span_ms"] != int64(1000) || d["async_4_to_image_ms"] != int64(4000) || d["image_generation_marker"] != true {
			t.Fatal(d)
		}
	})
}

func TestNumericFourIsNotAResult(t *testing.T) {
	for _, tc := range []struct {
		state           string
		result, tracked bool
	}{
		{"4", false, true}, {"4", true, true}, {`"4"`, false, false}, {`{"code":"4"}`, false, false},
	} {
		msg := imageTurnUser
		if tc.result {
			msg += "," + imageTurnResult
		}
		m := &probeTransport{statuses: []int{200}, body: `{"async_status":` + tc.state + `,"messages":[` + msg + `]}`}
		p := (&OpenAIBackendAPI{baseURL: "https://test.invalid", proxy: m}).ImageProbe("trace")
		ids, err := p.Check(t.Context(), true)
		if err != nil || (len(ids) > 0) != tc.result || p.ImageProcessing() {
			t.Fatal(tc, ids, err)
		}
		d := map[string]any{}
		p.AddDiagnostics(d)
		if (d["async_4_reads"] != nil) != tc.tracked || (d["async_4_to_image_ms"] != nil) != tc.result || (tc.result && d["async_4_to_image_ms"] != int64(0)) {
			t.Fatal(tc, d)
		}
	}
}

func TestAsyncTraceBoundedAndPrivate(t *testing.T) {
	var d imageDiagnostics
	for i := 0; i < 100; i++ {
		d.observe("secret-"+strconv.Itoa(i), true, imageTurnInfo{unknown: true}, false)
	}
	d.observe(float64(3), true, imageTurnInfo{unknown: true}, false)
	fields := map[string]any{}
	(&ImageProbe{diagnostics: d}).AddDiagnostics(fields)
	b, err := json.Marshal(fields)
	if err != nil || strings.Contains(string(b), "secret") || len(d.trace.path) > 8 || fields["async_changes"] != 100 || !strings.HasSuffix(fields["async_path"].(string), "… → number:3") {
		t.Fatal(string(b), err)
	}
}
