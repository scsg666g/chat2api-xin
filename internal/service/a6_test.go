package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type a6Fixture struct {
	sync.Mutex
	t         *testing.T
	server    *httptest.Server
	path      string
	key       string
	status    int
	version   int
	rate      int
	problem   string
	writes    []map[string]string
	reads     int
	q         QuotaOverview
	quotaFail bool
}

func fixtureA6(t *testing.T) (*a6Fixture, *A6Service) {
	t.Helper()
	f := &a6Fixture{t: t, path: filepath.Join(t.TempDir(), "merchant.json"), key: "a6sk_" + strings.Repeat("a", 40), status: 1, rate: 2000, version: 1}
	f.setQuota(30, 100, 100)
	f.server = httptest.NewServer(f)
	t.Cleanup(f.server.Close)
	return f, f.open()
}

func (f *a6Fixture) open() *A6Service {
	s := NewA6Service(f.path, &OverviewService{})
	s.client.base = f.server.URL
	s.quota = func(context.Context, bool) (QuotaOverview, error) {
		if f.quotaFail {
			return QuotaOverview{}, errors.New("test")
		}
		return f.q, nil
	}
	return s
}

func (f *a6Fixture) setQuota(images, eligible, covered int) {
	f.q = QuotaOverview{Normal: eligible, Combined: &images, Eligible: eligible, Covered: covered}
}

func (f *a6Fixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.Lock()
	defer f.Unlock()
	f.reads++
	if r.Header.Get("Authorization") != "Bearer "+f.key {
		f.t.Error("missing supplier key")
	}
	if r.Method != "GET" && r.Header.Get("Content-Type") != "application/json" {
		f.t.Error("missing content type")
	}
	w.Header().Set("Content-Type", "application/json")
	switch r.Method + " " + r.URL.Path {
	case "GET /channels/42/health":
		if f.problem == "rate" {
			w.Header().Set("Retry-After", "150")
			w.WriteHeader(429)
			fmt.Fprintf(w, `{"success":false,"message":%q,"code":"supplier_api_rate_limited"}`, f.key)
			return
		}
		fmt.Fprintf(w, `{"success":true,"data":{"channel_id":42,"status":%d,"binding_disabled":%t}}`, f.status, f.status == 2)
	case "GET /channels/page":
		fmt.Fprintf(w, `{"success":true,"data":{"total":1,"items":[{"channel_id":42,"name":"Test","status":%d,"updated_at":%d,"api_key_last4":"hide"}]}}`, f.status, f.version)
	case "GET /listings":
		if r.URL.Query().Get("channel_id") != "42" {
			f.t.Error("missing channel filter")
		}
		fmt.Fprintf(w, `{"success":true,"data":{"has_more":false,"items":[{"id":11,"channel_id":42,"platform_model":"image","charge_type":"per_request","price":{"buyer":{"input_micros":100},"estimated_merchant":{"input_micros":"80"}},"commission":{"fee_mode":"commission","qualification":"known","rate_bps":%d}}]}}`, f.rate)
	case "POST /channels/42/state/preview":
		switch f.problem {
		case "expired":
			fmt.Fprint(w, `{"success":true,"data":{"preview_id":"x","server_time":100,"expires_at":99,"items":[{"listing_id":11}]}}`)
			return
		case "no_protocol":
			fmt.Fprint(w, `{"success":true,"data":{"preview_id":"","items":[]}}`)
			return
		case "incomplete":
			fmt.Fprint(w, `{"success":true,"data":{"preview_id":"x","server_time":10,"expires_at":100,"items":[{"listing_id":11}]}}`)
			return
		}
		price := 100
		if f.problem == "quote" {
			price++
		}
		fmt.Fprintf(w, `{"success":true,"data":{"preview_id":"review","server_time":10,"expires_at":100,"items":[{"listing_id":11,"platform_bps":2000,"buyer_prices":{"input_price_micros":%d}}]}}`, price)
	case "PUT /channels/42/state":
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			f.t.Error(err)
		}
		f.writes = append(f.writes, body)
		if f.problem == "uncertain" {
			w.WriteHeader(503)
			fmt.Fprint(w, `{"success":false,"code":"unknown"}`)
			return
		}
		if body["state"] == "online" {
			f.status = 1
		} else {
			f.status = 2
		}
		f.version++
		if f.problem == "receipt" {
			fmt.Fprintf(w, `{"success":true,"data":{"batch_id":%q,"receipt":{"status":"committed"}}}`, body["batch_id"])
			return
		}
		fmt.Fprintf(w, `{"success":true,"data":{"batch_id":%q,"receipt":{"operation_id":%q,"status":"committed"}}}`, body["batch_id"], body["batch_id"]+"-C42")
	default:
		f.t.Errorf("unexpected operation: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(404)
	}
}

func (f *a6Fixture) enable(s *A6Service, restore bool) {
	f.t.Helper()
	c := s.record.Config
	c.Channel, c.AutoOffline, c.AutoRestore = 42, true, restore
	if _, err := s.Update(f.t.Context(), A6Update{Config: c, Key: f.key, Approve: restore}); err != nil {
		f.t.Fatal(err)
	}
}

func runA6(t *testing.T, s *A6Service, start int64, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		s.tick(t.Context(), start+int64(30*i))
	}
}

func TestA6CycleAndRestart(t *testing.T) {
	f, s := fixtureA6(t)
	runA6(t, s, 10000, 5)
	if f.reads != 0 {
		t.Fatal("disabled manager contacted A6")
	}
	f.enable(s, true)
	runA6(t, s, 10000, 2)
	s.tick(t.Context(), 10031)
	if len(f.writes) != 0 || s.status.Count != 2 {
		t.Fatal("confirmation or cadence bypassed")
	}
	s.tick(t.Context(), 10060)
	if len(f.writes) != 1 || f.writes[0]["state"] != "offline" || len(f.writes[0]) != 2 || s.record.Owned == nil || s.record.Pending {
		t.Fatalf("offline failed: %+v", s.snapshot())
	}
	s = f.open()
	f.setQuota(200, 100, 50)
	runA6(t, s, 10090, 19)
	if len(f.writes) != 1 || s.status.Count != 0 {
		t.Fatal("restart lost cooldown")
	}
	runA6(t, s, 10660, 4)
	if len(f.writes) != 1 {
		t.Fatal("restored early")
	}
	s.tick(t.Context(), 10780)
	if len(f.writes) != 2 || f.writes[1]["state"] != "online" || f.writes[1]["preview_id"] != "review" ||
		f.writes[0]["batch_id"] == f.writes[1]["batch_id"] || s.record.Owned != nil || s.record.Pending {
		t.Fatalf("restore failed: %+v", s.snapshot())
	}
}

func TestA6NoAutomationForMissingOrPartialEvidence(t *testing.T) {
	f, s := fixtureA6(t)
	f.enable(s, true)
	runA6(t, s, 10000, 2)
	f.quotaFail = true
	runA6(t, s, 10060, 1)
	f.quotaFail = false
	runA6(t, s, 10090, 2)
	f.q.Combined = nil
	runA6(t, s, 10150, 4)
	f.setQuota(0, 100, 79)
	runA6(t, s, 10270, 4)
	f.setQuota(1, 3, 3)
	f.q.HistoryUnavailable = true
	runA6(t, s, 10390, 4)
	if len(f.writes) != 0 || s.status.Count != 0 {
		t.Fatal("unsafe offline")
	}
	f.setQuota(100, 5, 5)
	runA6(t, s, 10510, 3)
	if len(f.writes) != 1 {
		t.Fatal("account threshold ignored")
	}
	f.setQuota(1000, 100, 49)
	runA6(t, s, 11500, 6)
	f.setQuota(199, 100, 50)
	runA6(t, s, 11700, 6)
	if len(f.writes) != 1 {
		t.Fatal("restore requires both thresholds")
	}
}

func TestA6SparseSamplesOnlyAllowConfirmedLowAccountOffline(t *testing.T) {
	f, s := fixtureA6(t)
	f.enable(s, true)
	f.q = QuotaOverview{Normal: 10, Eligible: 5}
	runA6(t, s, 10000, 2)
	if s.status.Count != 2 || len(f.writes) != 0 {
		t.Fatal("account-only evidence must wait for confirmation")
	}
	f.q.Eligible = 6
	runA6(t, s, 10060, 1)
	if s.status.Count != 0 || len(f.writes) != 0 {
		t.Fatal("recovery above threshold must reset confirmations")
	}
	f.q.Eligible = 1
	runA6(t, s, 10090, 3)
	if len(f.writes) != 1 || f.writes[0]["state"] != "offline" {
		t.Fatal("insufficient image samples masked low account count")
	}
	f.q = QuotaOverview{Normal: 80, Eligible: 80}
	runA6(t, s, 11000, 6)
	if len(f.writes) != 1 || s.status.Count != 0 {
		t.Fatal("account count alone restored the channel")
	}
}

func TestA6AllRestrictedVersusEmptyPool(t *testing.T) {
	f, s := fixtureA6(t)
	f.enable(s, false)
	f.q = QuotaOverview{}
	runA6(t, s, 10000, 4)
	if len(f.writes) != 0 {
		t.Fatal("empty pool triggered offline")
	}
	f.q = QuotaOverview{Normal: 10, Cooling: 10}
	runA6(t, s, 11000, 3)
	if len(f.writes) != 1 || f.writes[0]["state"] != "offline" {
		t.Fatal("fully restricted pool did not trigger offline")
	}
}

func TestA6Guards(t *testing.T) {
	for _, reason := range []string{"manual", "platform", "external", "price", "quote", "incomplete", "expired", "disabled", "uncertain", "receipt"} {
		t.Run(reason, func(t *testing.T) {
			f, s := fixtureA6(t)
			f.enable(s, reason != "disabled")
			f.problem = reason
			if reason == "manual" {
				f.status = 2
			}
			runA6(t, s, 10000, 3)
			s = f.open()
			switch reason {
			case "platform":
				f.status = 3
			case "external":
				f.version++
			case "price":
				f.rate++
			case "uncertain", "receipt":
				if !s.record.Pending {
					t.Fatal("did not lock uncertain result")
				}
				f.problem = ""
			}
			f.setQuota(300, 90, 90)
			runA6(t, s, 12000, 9)
			if reason == "price" || reason == "quote" {
				s = f.open()
				if s.record.ApprovedTerms != "" {
					t.Fatal("changed terms kept after restart")
				}
				f.rate, f.problem = 2000, ""
				runA6(t, s, 13000, 6)
			}
			if reason == "uncertain" {
				f.setQuota(0, 1, 1)
				runA6(t, s, 13000, 4)
			}
			if reason == "manual" && len(f.writes) != 0 || reason != "manual" && len(f.writes) != 1 {
				t.Fatalf("unexpected write: %v, %+v", f.writes, s.snapshot())
			}
		})
	}
}

func TestA6RestoreOnly(t *testing.T) {
	f, s := fixtureA6(t)
	c := s.record.Config
	c.Channel, c.AutoRestore = 42, true
	u := A6Update{Config: c, Key: f.key}
	if _, err := s.Update(t.Context(), u); err == nil {
		t.Fatal("accepted restore without approval")
	}
	u.Approve = true
	if _, err := s.Update(t.Context(), u); err != nil {
		t.Fatal(err)
	}
	runA6(t, s, 10000, 4)
	f.status = 2
	f.setQuota(300, 90, 90)
	runA6(t, s, 11000, 6)
	if len(f.writes) != 0 {
		t.Fatal("restore-only took over a manually disabled channel")
	}
}

func TestA6EnableRestoreAfterOffline(t *testing.T) {
	f, s := fixtureA6(t)
	f.enable(s, false)
	runA6(t, s, 10000, 3)
	c := s.record.Config
	c.AutoOffline, c.AutoRestore = false, true
	if _, err := s.Update(t.Context(), A6Update{Config: c, Revision: s.record.Revision, Approve: true}); err != nil {
		t.Fatal(err)
	}
	f.problem = "no_protocol"
	f.setQuota(300, 90, 90)
	runA6(t, s, 11000, 5)
	if len(f.writes) != 2 || f.writes[1]["state"] != "online" || len(f.writes[1]) != 2 {
		t.Fatalf("unexpected direct restore: %v", f.writes)
	}
}

func TestA6RetryAfterAndConfig(t *testing.T) {
	f, s := fixtureA6(t)
	c := s.record.Config
	c.HighImages = c.LowImages
	if _, err := s.Update(t.Context(), A6Update{Config: c, Key: f.key}); err == nil {
		t.Fatal("accepted overlapping thresholds")
	}
	f.enable(s, true)
	if _, err := s.Update(t.Context(), A6Update{Config: s.record.Config}); err == nil {
		t.Fatal("stale revision accepted")
	}
	f.problem = "rate"
	s.tick(t.Context(), 10000)
	n := f.reads
	runA6(t, s, 10030, 4)
	if f.reads != n || strings.Contains(s.status.Message, f.key) {
		t.Fatal("rate limit or key redaction failed")
	}
	f.problem = ""
	runA6(t, s, 10150, 1)
	if s.status.Count != 1 {
		t.Fatal("failed to resume after retry-after")
	}
	v, err := s.Update(t.Context(), A6Update{Revision: 1, Clear: true})
	if err != nil || v.HasKey || v.Config.AutoRestore || v.Config.AutoOffline || v.Owned {
		t.Fatal("disconnect failed")
	}
	data, err := os.ReadFile(s.path)
	if err != nil || strings.Contains(string(data), f.key) {
		t.Fatal("key was not cleared")
	}
}
