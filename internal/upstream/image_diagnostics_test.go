package upstream

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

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
	if len(d) != 0 {
		t.Fatal("ordinary success should not gain extra fields", d)
	}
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
