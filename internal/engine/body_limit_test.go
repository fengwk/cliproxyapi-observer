package engine

import (
	"net/http"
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

// The limit is the largest body any consumer accepts: price conditions or body
// capture. Zero lets the caller skip decoding the body entirely.
func TestRequestBodyLimitFollowsConsumers(t *testing.T) {
	s, _, p := fixture(t)
	for _, c := range []struct {
		name    string
		mode    string
		maxBody int
		pricer  int
		want    int
	}{
		{"nothing reads a body", CaptureModeOff, 0, 0, 0},
		{"headers capture reads none", CaptureModeHeaders, 4096, 0, 0},
		{"body capture", CaptureModeHeadersAndBody, 4096, 0, 4096},
		{"price conditions", CaptureModeOff, 0, 32 << 20, 32 << 20},
		{"capture mode does not shrink price conditions", CaptureModeHeadersAndBody, 4096, 32 << 20, 32 << 20},
		{"capture beyond price conditions", CaptureModeHeadersAndBody, 8 << 20, 1 << 20, 8 << 20},
	} {
		t.Run(c.name, func(t *testing.T) {
			p.bodyLimit = c.pricer
			configureCapture(t, s, c.mode, func(v *Settings) {
				if c.maxBody > 0 {
					v.MaxBodyBytes = c.maxBody
				}
			})
			if got := s.RequestBodyLimit(); got != c.want {
				t.Fatalf("limit %d, want %d", got, c.want)
			}
		})
	}
	must(t, s.Close())
	if got := s.RequestBodyLimit(); got != 0 {
		t.Fatalf("closed store limit %d, want 0", got)
	}
}
