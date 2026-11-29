package engine

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
)

// A caller that withheld a body no consumer can use still records its size and
// the too_large status, exactly as if it had passed the whole payload.
func TestCaptureWithheldBodyRecordsTooLarge(t *testing.T) {
	s, now, _ := fixture(t)
	k, _ := key(t, s, KeySpec{Enabled: true})
	settings := configureCapture(t, s, CaptureModeHeadersAndBody, nil)
	size := int64(settings.MaxBodyBytes) + 1
	if !s.Capture(CaptureInput{RequestID: "withheld", TraceID: "withheld", KeyID: k.ID, Headers: http.Header{"Accept": {"*/*"}}, BodyBytes: size, At: *now}) {
		t.Fatal("capture rejected")
	}
	drainCapture(s)
	must(t, s.RecordUsage(usageFor(k, "withheld-exec", "withheld", *now)))
	d, e := s.Detail("withheld-exec")
	must(t, e)
	if d.CaptureStatus != captureStatusTooLarge || d.BodyStatus != captureStatusTooLarge || d.CaptureReason != captureReasonBodyTooLarge ||
		d.OriginalBytes != size || string(d.Body) != "null" || d.HeadersStatus != captureStatusAvailable {
		t.Fatal(d)
	}
}

// A caller that never receives bodies is captured as headers only in every
// mode: the body is disabled rather than reported as malformed, and nothing is
// counted as a drop.
func TestCaptureWithoutBodiesKeepsHeaders(t *testing.T) {
	s, now, _ := fixture(t)
	k, _ := key(t, s, KeySpec{Enabled: true})
	configureCapture(t, s, CaptureModeHeadersAndBody, nil)
	if !s.Capture(CaptureInput{RequestID: "nobody", TraceID: "nobody", KeyID: k.ID, Headers: http.Header{"Accept": {"application/json"}}, NoBody: true, At: *now}) {
		t.Fatal("capture rejected")
	}
	drainCapture(s)
	must(t, s.RecordUsage(usageFor(k, "nobody-exec", "nobody", *now)))
	d, e := s.Detail("nobody-exec")
	must(t, e)
	if d.HeadersStatus != captureStatusAvailable || d.BodyStatus != captureStatusDisabled || d.CaptureStatus != captureStatusAvailable ||
		string(d.Body) != "null" || d.Headers.Get("Accept") != "application/json" || d.OriginalBytes != 0 {
		t.Fatal(d)
	}
	if h := s.Health(); h.DroppedCaptures != 0 {
		t.Fatalf("headers-only capture counted drops: %v", h.CaptureDrops)
	}
}

// Each consumer has its own limit, so a caller streams a body only for
// conditions that can read it and copies one only for capture that can keep
// it. Zero means the caller can skip that work entirely.
func TestBodyLimitsFollowConsumers(t *testing.T) {
	s, _, p := fixture(t)
	for _, c := range []struct {
		name          string
		mode          string
		maxBody       int
		pricer        int
		wantCondition int
		wantCapture   int
	}{
		{"nothing reads a body", CaptureModeOff, 0, 0, 0, 0},
		{"headers capture keeps no body", CaptureModeHeaders, 4096, 0, 0, 0},
		{"body capture", CaptureModeHeadersAndBody, 4096, 0, 0, 4096},
		{"price conditions", CaptureModeOff, 0, 32 << 20, 32 << 20, 0},
		{"the two limits are independent", CaptureModeHeadersAndBody, 8 << 20, 1 << 20, 1 << 20, 8 << 20},
	} {
		t.Run(c.name, func(t *testing.T) {
			p.bodyLimit = c.pricer
			configureCapture(t, s, c.mode, func(v *Settings) {
				if c.maxBody > 0 {
					v.MaxBodyBytes = c.maxBody
				}
			})
			if got := s.ConditionBodyLimit(); got != c.wantCondition {
				t.Fatalf("condition limit %d, want %d", got, c.wantCondition)
			}
			if got := s.CaptureBodyLimit(); got != c.wantCapture {
				t.Fatalf("capture limit %d, want %d", got, c.wantCapture)
			}
		})
	}
	must(t, s.Close())
	if s.ConditionBodyLimit() != 0 || s.CaptureBodyLimit() != 0 {
		t.Fatalf("closed store limits %d/%d, want 0/0", s.ConditionBodyLimit(), s.CaptureBodyLimit())
	}
}

// A streamed body reaches the pricer once, with its size, and yields the same
// admission facts as AdmitWithBody. Without a body the pricer still decides
// what "unknown" means, so it is asked with an empty stream.
func TestAdmitWithBodyReaderStreamsToPricer(t *testing.T) {
	s, now, p := fixture(t)
	p.snapshot = map[string]bool{"fingerprint": true}
	k, _ := key(t, s, KeySpec{Enabled: true})
	const body = `{"speed":"fast"}`
	must(t, s.AdmitWithBodyReader(Admission{RequestID: "streamed", TraceID: "streamed-trace", KeyID: k.ID, Model: "gpt-exact", At: *now}, strings.NewReader(body), len(body)))
	if string(p.snapshotBody) != body || p.snapshotSize != len(body) {
		t.Fatalf("pricer saw %q (%d bytes), want %q (%d)", p.snapshotBody, p.snapshotSize, body, len(body))
	}
	must(t, s.Complete("streamed", *now))
	u := event(k, "streamed-usage", *now)
	u.TraceID = "streamed-trace"
	must(t, s.RecordUsage(u))
	if p.facts["fingerprint"] != true {
		t.Fatalf("quote did not receive the streamed admission facts: %v", p.facts)
	}

	must(t, s.AdmitWithBodyReader(Admission{RequestID: "bodyless", TraceID: "bodyless-trace", KeyID: k.ID, Model: "gpt-exact", At: *now}, nil, 0))
	if len(p.snapshotBody) != 0 || p.snapshotSize != 0 {
		t.Fatalf("a request without a body streamed %q (%d bytes)", p.snapshotBody, p.snapshotSize)
	}
}

// A caller that hands over a private copy lets the store keep it as is, and
// every other caller still gets a copy of its buffer. The queued job is read
// straight from a queue no worker drains, so the check does not race with one.
func TestCaptureCopiesBodyOnlyWhenNotOwned(t *testing.T) {
	s, now, _ := fixture(t)
	k, _ := key(t, s, KeySpec{Enabled: true})
	configureCapture(t, s, CaptureModeHeadersAndBody, nil)
	close(s.captures)
	s.worker.Wait()
	s.captures = make(chan CaptureInput, 4)
	for _, owned := range []bool{false, true} {
		body := []byte(`{"max_tokens":1}`)
		if !s.Capture(CaptureInput{RequestID: "r", TraceID: "t", KeyID: k.ID, Body: body, BodyOwned: owned, At: *now}) {
			t.Fatalf("owned=%v: capture rejected", owned)
		}
		job := <-s.captures
		if !bytes.Equal(job.Body, body) {
			t.Fatalf("owned=%v: queued body %q, want %q", owned, job.Body, body)
		}
		if shared := &job.Body[0] == &body[0]; shared != owned {
			t.Fatalf("owned=%v: queued body shares the caller's buffer = %v", owned, shared)
		}
	}
}
