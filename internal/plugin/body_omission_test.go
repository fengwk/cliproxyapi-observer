package plugin

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
	"time"
	"unsafe"

	"github.com/fengwk/cliproxyapi-observer/internal/engine"
	"github.com/fengwk/cliproxyapi-observer/internal/pricing"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

var bodyOmissionCapabilities = []string{
	"frontend_auth_provider_omit_body",
	"request_interceptor_omit_body_after",
	"request_interceptor_omit_body_before",
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// registeredManager registers a fresh manager the way a host of that schema
// would and returns what Observer declared.
func registeredManager(t *testing.T, schema uint32, config string) (*Manager, registration) {
	t.Helper()
	m := NewManager(nil)
	var reg registration
	cfg := config + "db: " + filepath.Join(t.TempDir(), "observer.db")
	if err := json.Unmarshal(call(t, m, "plugin.register", lifecycleRequest{[]byte(cfg), schema}), &reg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { call(t, m, "plugin.shutdown", nil) })
	return m, reg
}

// Hosts below schema 7 keep the original declaration. Schema 7 hosts (CPA
// v8.0.44-v8.0.46) omit interceptor bodies only, so authentication omission is
// declared from schema 8 on; the before-auth body goes away only when
// inspection is switched off.
func TestRegistrationOmitsUnusedBodies(t *testing.T) {
	const off = "inspect_request_body: false\n"
	auth, after, before := bodyOmissionCapabilities[0], bodyOmissionCapabilities[1], bodyOmissionCapabilities[2]
	for _, c := range []struct {
		name     string
		schema   uint32
		config   string
		want     uint32
		declared []string
	}{
		{"schema 6 keeps the original declaration", 6, "", 6, nil},
		{"schema 6 has nothing to omit with inspection off", 6, off, 6, nil},
		{"schema 7 omits the after-auth body", 7, "", 7, []string{after}},
		{"schema 7 with inspection off also omits the before-auth body", 7, off, 7, []string{after, before}},
		{"schema 8 also omits the authentication body", 8, "", 7, []string{auth, after}},
		{"newest host omits authentication and after-auth bodies", pluginabi.SchemaVersion, "", 7, []string{auth, after}},
		{"schema 8 with inspection off omits every body", 8, off, 7, []string{auth, after, before}},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, reg := registeredManager(t, c.schema, c.config)
			if reg.SchemaVersion != c.want || reg.Capabilities["frontend_auth_provider_exclusive"] {
				t.Fatalf("registration: %+v", reg)
			}
			for _, name := range []string{"frontend_auth_provider", "request_interceptor", "request_lifecycle_plugin", "usage_plugin", "management_api"} {
				if !reg.Capabilities[name] {
					t.Fatalf("%s missing: %+v", name, reg)
				}
			}
			want := map[string]bool{}
			for _, name := range c.declared {
				want[name] = true
			}
			for _, name := range bodyOmissionCapabilities {
				if reg.Capabilities[name] != want[name] {
					t.Fatalf("%s = %v, want %v: %+v", name, reg.Capabilities[name], want[name], reg)
				}
			}
		})
	}
}

// A host config change re-declares the capabilities, so switching inspection
// takes effect on the next reconfigure without replacing the plugin.
func TestReconfigureRedeclaresBodyInspection(t *testing.T) {
	m, reg := registeredManager(t, 7, "")
	db := m.cfg.DB
	if reg.Capabilities["request_interceptor_omit_body_before"] {
		t.Fatal("default registration omitted the before body")
	}
	reconfigure := func(config string) registration {
		t.Helper()
		var out registration
		if err := json.Unmarshal(call(t, m, "plugin.reconfigure", lifecycleRequest{[]byte(config + "db: " + db), 7}), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if !reconfigure("inspect_request_body: false\n").Capabilities["request_interceptor_omit_body_before"] {
		t.Fatal("inspection off did not omit the before body")
	}
	if reconfigure("").Capabilities["request_interceptor_omit_body_before"] {
		t.Fatal("inspection back on kept omitting the before body")
	}
}

// inspect_request_body must be a real boolean, like every other option.
func TestInspectRequestBodyConfigIsStrict(t *testing.T) {
	for _, c := range []struct {
		config string
		ok     bool
		want   bool
	}{
		{"", true, true},
		{"inspect_request_body: true", true, true},
		{"inspect_request_body: false", true, false},
		{"inspect_request_body: 1", false, false},
		{`inspect_request_body: "false"`, false, false},
		{"inspect_request_body: [false]", false, false},
	} {
		got, err := parseConfig([]byte(c.config))
		if (err == nil) != c.ok || err == nil && got.InspectRequestBody != c.want {
			t.Errorf("%q: inspect=%v err=%v, want ok=%v inspect=%v", c.config, got.InspectRequestBody, err, c.ok, c.want)
		}
	}
}

// Management health tells an operator whether bodies are inspected and whether
// the host honors every omission Observer declares (schema 8+).
func TestHealthReportsRequestBodyHandling(t *testing.T) {
	for _, c := range []struct {
		schema   uint32
		config   string
		inspect  bool
		omission bool
	}{
		{6, "", true, false},
		{6, "inspect_request_body: false\n", false, false},
		{7, "", true, false},
		{8, "", true, true},
		{8, "inspect_request_body: false\n", false, true},
		{pluginabi.SchemaVersion, "", true, true},
	} {
		m, _ := registeredManager(t, c.schema, c.config)
		var health healthResponse
		response := m.serveHealth()
		if json.Unmarshal(response.Body, &health) != nil || health.RequestBodyInspection != c.inspect || health.RequestBodyOmission != c.omission {
			t.Fatalf("schema %d %q health: %s", c.schema, c.config, response.Body)
		}
	}
}

// The views must decode everything except the body exactly as the SDK types do,
// and must leave the embedded body untouched. A future SDK decoder method on
// these types would be promoted through the embedding and silently bypass the
// lazy field; this fails first.
func TestBodyViewsMatchSDKDecoding(t *testing.T) {
	intercept := pluginapi.RequestInterceptRequest{
		RequestID: "r", TraceID: "t", SourceFormat: "openai", ToFormat: "codex", Model: "m", RequestedModel: "rm",
		Stream: true, Headers: http.Header{"X-Probe": {"a", "b"}}, Body: []byte("payload"), CallerScope: "scope",
		Metadata: map[string]any{"key": "value", "nested": map[string]any{"n": float64(1)}},
	}
	var view interceptRequest
	var sdk pluginapi.RequestInterceptRequest
	raw := mustJSON(t, intercept)
	if json.Unmarshal(raw, &view) != nil || json.Unmarshal(raw, &sdk) != nil {
		t.Fatal("decode failed")
	}
	if view.RequestInterceptRequest.Body != nil || view.Body.Len() != len("payload") {
		t.Fatalf("intercept body was not kept lazy: embedded=%q len=%d", view.RequestInterceptRequest.Body, view.Body.Len())
	}
	sdk.Body = nil
	if !reflect.DeepEqual(view.RequestInterceptRequest, sdk) {
		t.Fatalf("intercept fields differ:\nview %+v\nsdk  %+v", view.RequestInterceptRequest, sdk)
	}

	authReq := pluginapi.FrontendAuthRequest{
		Method: http.MethodPost, Path: "/v1/responses", Headers: http.Header{"Authorization": {"Bearer x"}},
		Query: url.Values{"key": {"v"}}, Body: []byte("raw"), DecodedBody: []byte("decoded"),
	}
	var authView authRequest
	var authSDK pluginapi.FrontendAuthRequest
	raw = mustJSON(t, authReq)
	if json.Unmarshal(raw, &authView) != nil || json.Unmarshal(raw, &authSDK) != nil {
		t.Fatal("auth decode failed")
	}
	if authView.FrontendAuthRequest.Body != nil || authView.FrontendAuthRequest.DecodedBody != nil ||
		authView.Body.Len() != len("raw") || authView.DecodedBody.Len() != len("decoded") {
		t.Fatalf("auth bodies were not kept lazy: %+v", authView)
	}
	authSDK.Body, authSDK.DecodedBody = nil, nil
	if !reflect.DeepEqual(authView.FrontendAuthRequest, authSDK) {
		t.Fatalf("auth fields differ:\nview %+v\nsdk  %+v", authView.FrontendAuthRequest, authSDK)
	}
}

// Len and Decode must agree with encoding/json for every Base64 padding shape,
// including hosts or tools that escape the string.
func TestLazyBodyMatchesEncodingJSON(t *testing.T) {
	for _, size := range []int{0, 1, 2, 3, 4, 5, 1023, 1 << 16} {
		payload := bytes.Repeat([]byte{0xfb, 'x', '/'}, size)[:size]
		var r interceptRequest
		if err := json.Unmarshal(mustJSON(t, pluginapi.RequestInterceptRequest{RequestID: "r", Body: payload}), &r); err != nil {
			t.Fatal(err)
		}
		got, err := r.Body.Decode()
		if r.RequestID != "r" || r.Body.Len() != size || err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("size %d: len %d, decode %d bytes, err %v", size, r.Body.Len(), len(got), err)
		}
		streamed, err := io.ReadAll(r.Body.Reader())
		if err != nil || !bytes.Equal(streamed, payload) {
			t.Fatalf("size %d: streamed %d bytes, err %v", size, len(streamed), err)
		}
	}
	var escaped interceptRequest
	if err := json.Unmarshal([]byte(`{"Body":"e30\u003d"}`), &escaped); err != nil {
		t.Fatal(err)
	}
	if got, err := escaped.Body.Decode(); err != nil || string(got) != "{}" || escaped.Body.Len() < 2 {
		t.Fatalf("escaped body: %q len %d err %v", got, escaped.Body.Len(), err)
	}
	if streamed, err := io.ReadAll(escaped.Body.Reader()); err != nil || string(streamed) != "{}" {
		t.Fatalf("escaped body streamed %q, err %v", streamed, err)
	}
	var null interceptRequest
	if err := json.Unmarshal([]byte(`{"Body":null}`), &null); err != nil || null.Body.Len() != 0 {
		t.Fatalf("null body: len %d err %v", null.Body.Len(), err)
	}
	if got, err := null.Body.Decode(); got != nil || err != nil {
		t.Fatalf("null body decoded to %q, %v", got, err)
	}
	if streamed, err := io.ReadAll(null.Body.Reader()); err != nil || len(streamed) != 0 {
		t.Fatalf("null body streamed %q, err %v", streamed, err)
	}
	if json.Unmarshal([]byte(`{"Body":12}`), &escaped) == nil {
		t.Fatal("non-string body accepted")
	}
	var bad interceptRequest
	if err := json.Unmarshal([]byte(`{"Body":"@@@@"}`), &bad); err != nil {
		t.Fatalf("a malformed body must not fail the envelope: %v", err)
	}
	if _, err := bad.Body.Decode(); err == nil {
		t.Fatal("malformed Base64 decoded")
	}
	if _, err := io.ReadAll(bad.Body.Reader()); err == nil {
		t.Fatal("malformed Base64 streamed")
	}
	var badEscaped interceptRequest
	if err := json.Unmarshal([]byte(`{"Body":"@@\u0040@"}`), &badEscaped); err != nil {
		t.Fatalf("a malformed escaped body must not fail the envelope: %v", err)
	}
	if _, err := io.ReadAll(badEscaped.Body.Reader()); err == nil {
		t.Fatal("malformed escaped Base64 streamed")
	}
}

// Streaming is what keeps a large body out of the plugin's memory: reading it
// end to end allocates a small fixed buffer, not a copy the size of the body,
// while Decode has to allocate the whole payload. Other goroutines can only add
// to an allocation count, so the least of several attempts is the reader's own.
func TestLazyBodyReaderDoesNotCopyThePayload(t *testing.T) {
	const (
		size     = 8 << 20
		attempts = 5
	)
	var r interceptRequest
	if err := json.Unmarshal(mustJSON(t, pluginapi.RequestInterceptRequest{RequestID: "r", Body: bytes.Repeat([]byte("x"), size)}), &r); err != nil {
		t.Fatal(err)
	}
	least := func(read func()) uint64 {
		best := uint64(1<<63 - 1)
		for range attempts {
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			read()
			runtime.ReadMemStats(&after)
			best = min(best, after.TotalAlloc-before.TotalAlloc)
		}
		return best
	}
	var streamed int64
	streamAlloc := least(func() { streamed, _ = io.Copy(io.Discard, r.Body.Reader()) })
	decodeAlloc := least(func() { _, _ = r.Body.Decode() })
	if streamed != size || streamAlloc > size/8 {
		t.Fatalf("streaming %d bytes allocated at least %d KiB, want under %d KiB", streamed, streamAlloc>>10, size/8>>10)
	}
	if decodeAlloc < size {
		t.Fatalf("Decode allocated %d KiB; the comparison above proves nothing", decodeAlloc>>10)
	}
}

// Skipping the copy is the point of the view: the token must stay inside the
// host buffer. If a future encoding/json copies it, the memory win is gone.
func TestLazyBodyViewsItsInput(t *testing.T) {
	raw := mustJSON(t, pluginapi.RequestInterceptRequest{RequestID: "r", Body: bytes.Repeat([]byte("a"), 4096)})
	var r interceptRequest
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatal(err)
	}
	start := uintptr(unsafe.Pointer(unsafe.SliceData(raw)))
	token := uintptr(unsafe.Pointer(unsafe.SliceData(r.Body.token)))
	if token < start || token+uintptr(len(r.Body.token)) > start+uintptr(len(raw)) {
		t.Fatal("lazy body copied its input instead of viewing it")
	}
}

func bodyPricing(t *testing.T) pricing.Config {
	t.Helper()
	fast := int64(10_000_000)
	return pricing.Config{Auto: false, Source: pricing.SourceV2, Prices: []pricing.ManualPrice{{
		Model: "priced", Provider: "openai",
		Definition: pricing.PricingDefinition{
			Base: pricing.RateSet{Input: 1_000_000},
			Overrides: []pricing.Override{{
				ID: "fast", When: pricing.Condition{RequestBody: &pricing.RequestBodyCondition{Path: "/speed", Equals: pricing.JSONString("fast")}},
				Rates: pricing.RatePatch{Input: &fast},
			}},
		},
	}}}
}

func updateSettings(t *testing.T, m *Manager, change func(*engine.Settings)) engine.Settings {
	t.Helper()
	settings, err := m.store.Settings()
	if err != nil {
		t.Fatal(err)
	}
	change(&settings)
	if settings, err = m.store.UpdateSettings(settings); err != nil {
		t.Fatal(err)
	}
	return settings
}

// A body is streamed or copied only for a feature that can use a body of that
// size, and an untouched body still reports how large it was. Price conditions
// stream it; only capture makes a copy, and only up to its own limit.
func TestOwnedBodyIsPreparedOnlyWhenUsable(t *testing.T) {
	m, _ := registeredManager(t, 7, "")
	body := func(n int) lazyBody {
		var b lazyBody
		if err := b.UnmarshalJSON(mustJSON(t, bytes.Repeat([]byte("a"), n))); err != nil {
			t.Fatal(err)
		}
		return b
	}
	prepare := func(n int) requestBody {
		m.mu.RLock()
		defer m.mu.RUnlock()
		return m.requestBodyLocked(body(n))
	}
	check := func(label string, n int, wantSize int, wantStream, wantCopy bool) {
		t.Helper()
		rb := prepare(n)
		if !rb.Inspected || rb.Size != wantSize || (rb.Snapshot != nil) != wantStream || (rb.Capture != nil) != wantCopy {
			t.Fatalf("%s: size=%d inspected=%v stream=%v copy=%v, want size=%d stream=%v copy=%v",
				label, rb.Size, rb.Inspected, rb.Snapshot != nil, rb.Capture != nil, wantSize, wantStream, wantCopy)
		}
	}
	check("no consumer", 100, 100, false, false)
	updateSettings(t, m, func(s *engine.Settings) { s.CaptureMode, s.CaptureEnabled = engine.CaptureModeHeaders, true })
	check("headers capture keeps no body", 100, 100, false, false)

	settings := updateSettings(t, m, func(s *engine.Settings) {
		s.CaptureMode, s.CaptureEnabled, s.MaxBodyBytes = engine.CaptureModeHeadersAndBody, true, 64
	})
	check("body capture copies a small body", settings.MaxBodyBytes, settings.MaxBodyBytes, false, true)
	check("body capture skips a larger one", settings.MaxBodyBytes+1, settings.MaxBodyBytes+1, false, false)

	updateSettings(t, m, func(s *engine.Settings) {
		s.CaptureMode, s.CaptureEnabled, s.Pricing = engine.CaptureModeOff, false, bodyPricing(t)
	})
	check("a price condition streams, never copies", 1<<16, 1<<16, true, false)
	check("an absent body has nothing to stream", 0, 0, false, false)

	updateSettings(t, m, func(s *engine.Settings) {
		s.CaptureMode, s.CaptureEnabled, s.MaxBodyBytes = engine.CaptureModeHeadersAndBody, true, 64
	})
	check("the two features are independent", 64, 64, true, true)
	check("a body only the condition can read", 1<<16, 1<<16, true, false)
}

// With inspection off nothing is read, streamed or copied, whatever the host
// still sends.
func TestInspectionOffNeverReadsBodies(t *testing.T) {
	m, _ := registeredManager(t, 6, "inspect_request_body: false\n")
	updateSettings(t, m, func(s *engine.Settings) {
		s.CaptureMode, s.CaptureEnabled, s.Pricing = engine.CaptureModeHeadersAndBody, true, bodyPricing(t)
	})
	var b lazyBody
	if err := b.UnmarshalJSON(mustJSON(t, []byte(`{"speed":"fast"}`))); err != nil {
		t.Fatal(err)
	}
	m.mu.RLock()
	rb := m.requestBodyLocked(b)
	m.mu.RUnlock()
	if rb.Size != 0 || rb.Inspected || rb.Snapshot != nil || rb.Capture != nil {
		t.Fatalf("inspection off: %+v", rb)
	}
}

// Turning inspection off degrades the two body features visibly and safely:
// capture keeps headers and reports the body as disabled, and a requestBody
// condition is unknown instead of guessed.
func TestInspectionOffDegradesBodyFeatures(t *testing.T) {
	m, _ := registeredManager(t, 7, "inspect_request_body: false\n")
	updateSettings(t, m, func(s *engine.Settings) {
		s.CaptureMode, s.CaptureEnabled, s.Pricing = engine.CaptureModeHeadersAndBody, true, bodyPricing(t)
	})
	k, secret, err := m.store.CreateKey(engine.KeySpec{Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	auth := authenticateTest(t, m, pluginapi.FrontendAuthRequest{Method: http.MethodPost, Path: "/v1/chat/completions", Headers: http.Header{"Authorization": {"Bearer " + secret}}})
	// A host that honors inspect_request_body: false sends no body.
	var before pluginapi.RequestInterceptResponse
	_ = json.Unmarshal(call(t, m, "request.intercept_before", pluginapi.RequestInterceptRequest{
		RequestID: "off-admission", TraceID: "off-trace", RequestedModel: "priced", Headers: http.Header{"X-Probe": {"kept"}},
		Metadata: map[string]any{
			coreexecutor.CallerScopeMetadataKey: session.CallerScope(auth.Principal),
			coreexecutor.RequestPathMetadataKey: "/v1/chat/completions",
		},
	}), &before)
	if before.Terminate {
		t.Fatalf("admission denied: %+v", before)
	}
	call(t, m, "request.complete", pluginapi.RequestCompletion{RequestID: "off-admission", CompletedAt: time.Now()})
	call(t, m, "usage.handle", pluginapi.UsageRecord{
		RequestID: "off-usage", TraceID: "off-trace", APIKey: "observer:" + k.ID, AccessProvider: AccessProvider,
		Generate: true, Provider: "openai", Model: "priced", RequestedAt: time.Now(),
		Detail: pluginapi.UsageDetail{InputTokens: 1, TotalTokens: 1},
	})
	d := awaitDetail(t, m, "off-usage", func(d engine.Detail) bool { return d.HeadersStatus == "available" })
	if d.BodyStatus != "disabled" || string(d.Body) != "null" || d.Headers.Get("X-Probe") != "kept" {
		t.Fatalf("capture without bodies: %+v", d)
	}
	if d.PriceQuote.Reason != "missing_facts" || d.Record.CostMicroUSD != 0 {
		t.Fatalf("a condition without a body was guessed: %+v", d.PriceQuote)
	}
}

// awaitDetail waits for the asynchronous capture worker, which owns content
// writes, to satisfy ready.
func awaitDetail(t *testing.T, m *Manager, id string, ready func(engine.Detail) bool) engine.Detail {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		d, err := m.store.Detail(id)
		if err == nil && ready(d) {
			return d
		}
		if time.Now().After(deadline) {
			t.Fatalf("detail %s not ready: %+v (%v)", id, d, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A body that cannot be decoded is unknown content, never a way past
// admission. v1.2.1 failed open on a malformed envelope. Capture is on so the
// body is really decoded and fails there.
func TestMalformedBodyDoesNotBypassAdmission(t *testing.T) {
	m, _ := registeredManager(t, 7, "")
	updateSettings(t, m, func(s *engine.Settings) {
		s.CaptureMode, s.CaptureEnabled = engine.CaptureModeHeadersAndBody, true
	})
	_, secret, err := m.store.CreateKey(engine.KeySpec{Enabled: true, MaxConcurrent: 1})
	if err != nil {
		t.Fatal(err)
	}
	auth := authenticateTest(t, m, pluginapi.FrontendAuthRequest{Method: http.MethodPost, Path: "/v1/chat/completions", Headers: http.Header{"Authorization": {"Bearer " + secret}}})
	envelope := func(id string) []byte {
		meta := mustJSON(t, map[string]any{
			coreexecutor.CallerScopeMetadataKey: session.CallerScope(auth.Principal),
			coreexecutor.RequestPathMetadataKey: "/v1/chat/completions",
		})
		return []byte(`{"RequestID":"` + id + `","TraceID":"` + id + `","RequestedModel":"m","Body":"@@@@","Metadata":` + string(meta) + `}`)
	}
	decide := func(id string) pluginapi.RequestInterceptResponse {
		t.Helper()
		out, err := m.HandleCall("request.intercept_before", envelope(id))
		if err != nil {
			t.Fatal(err)
		}
		var env struct {
			Result pluginapi.RequestInterceptResponse `json:"result"`
		}
		if json.Unmarshal(out, &env) != nil {
			t.Fatalf("response: %s", out)
		}
		return env.Result
	}
	if first := decide("first"); first.Terminate || m.store.Health().ActiveRequests != 1 {
		t.Fatalf("first request: %+v", first)
	}
	if second := decide("second"); !second.Terminate || second.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("a malformed body skipped the concurrency limit: %+v", second)
	}
	call(t, m, "request.complete", pluginapi.RequestCompletion{RequestID: "first", CompletedAt: time.Now()})
}

// Every borrowed method must be finished with the host buffer when it returns:
// the host frees it then, and a retained view would read freed memory. Each
// case scribbles over the request after the call and checks what the plugin
// kept.
func TestBorrowedRequestsAreNotRetained(t *testing.T) {
	m, _ := registeredManager(t, 7, "")
	updateSettings(t, m, func(s *engine.Settings) {
		s.CaptureMode, s.CaptureEnabled = engine.CaptureModeHeadersAndBody, true
	})
	k, secret, err := m.store.CreateKey(engine.KeySpec{Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	// What the host would free; the call must not depend on it afterwards.
	borrow := func(method string, request any) []byte {
		t.Helper()
		buf := append([]byte(nil), mustJSON(t, request)...)
		out, err := m.HandleCall(method, buf)
		if err != nil {
			t.Fatal(err)
		}
		for i := range buf {
			buf[i] = 0xA5
		}
		return out
	}
	checked := map[string]bool{}

	t.Run(pluginabi.MethodFrontendAuthAuthenticate, func(t *testing.T) {
		checked[pluginabi.MethodFrontendAuthAuthenticate] = true
		out := borrow(pluginabi.MethodFrontendAuthAuthenticate, pluginapi.FrontendAuthRequest{
			Method: http.MethodPost, Path: "/v1/chat/completions",
			Headers: http.Header{"Authorization": {"Bearer " + secret}}, Body: []byte(`{"model":"m"}`), DecodedBody: []byte(`{"model":"m"}`),
		})
		var env struct {
			Result pluginapi.FrontendAuthResponse `json:"result"`
		}
		if json.Unmarshal(out, &env) != nil || !env.Result.Authenticated || env.Result.Principal != "observer:"+k.ID {
			t.Fatalf("authentication: %s", out)
		}
		scope, ok := m.scopes.Load(session.CallerScope(env.Result.Principal))
		if !ok || scope.(callerScope).KeyID != k.ID {
			t.Fatalf("retained scope: %+v", scope)
		}
	})

	t.Run(pluginabi.MethodRequestInterceptBefore, func(t *testing.T) {
		checked[pluginabi.MethodRequestInterceptBefore] = true
		principal := "observer:" + k.ID
		borrow(pluginabi.MethodRequestInterceptBefore, pluginapi.RequestInterceptRequest{
			RequestID: "borrowed-admission", TraceID: "borrowed-trace", RequestedModel: "model-x",
			Headers: http.Header{"X-Probe": {"visible"}}, Body: []byte(`{"input":"kept"}`),
			Metadata: map[string]any{
				coreexecutor.CallerScopeMetadataKey: session.CallerScope(principal),
				coreexecutor.RequestPathMetadataKey: "/v1/chat/completions",
			},
		})
		// The capture worker reads what was queued after the buffer is gone.
		if owner, ok := m.admitted.Load("borrowed-admission"); !ok || owner != k.ID {
			t.Fatalf("retained admission: %v %v", owner, ok)
		}
		call(t, m, "request.complete", pluginapi.RequestCompletion{RequestID: "borrowed-admission", CompletedAt: time.Now()})
		call(t, m, "usage.handle", pluginapi.UsageRecord{
			RequestID: "borrowed-usage", TraceID: "borrowed-trace", APIKey: principal, AccessProvider: AccessProvider,
			Generate: true, Provider: "openai", Model: "model-x", RequestedAt: time.Now(),
		})
		d := awaitDetail(t, m, "borrowed-usage", func(d engine.Detail) bool { return d.BodyStatus == "available" })
		if string(d.Body) != `{"input":"kept"}` || d.Headers.Get("X-Probe") != "visible" {
			t.Fatalf("captured content changed after the buffer was reused: body=%s headers=%v", d.Body, d.Headers)
		}
	})

	t.Run(pluginabi.MethodRequestInterceptAfter, func(t *testing.T) {
		checked[pluginabi.MethodRequestInterceptAfter] = true
		out := borrow(pluginabi.MethodRequestInterceptAfter, pluginapi.RequestInterceptRequest{RequestID: "after", Body: []byte(`{"input":"ignored"}`)})
		var env struct {
			OK     bool                               `json:"ok"`
			Result pluginapi.RequestInterceptResponse `json:"result"`
		}
		if json.Unmarshal(out, &env) != nil || !env.OK || env.Result.Terminate || len(env.Result.Body) != 0 {
			t.Fatalf("after-auth: %s", out)
		}
	})

	for method := range borrowedMethods {
		if !checked[method] {
			t.Errorf("%s is borrowed but has no retention check", method)
		}
	}
	if BorrowsRequest(pluginabi.MethodPluginRegister) || BorrowsRequest(pluginabi.MethodUsageHandle) {
		t.Error("lifecycle and usage requests must keep being copied")
	}
}

// offline makes the price list refresh, which starts as soon as a manager
// opens, fail at once instead of downloading and parsing megabytes in the
// background of a measurement.
func offline(t *testing.T) {
	t.Helper()
	previous := http.DefaultTransport
	http.DefaultTransport = transportFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("offline") })
	t.Cleanup(func() { http.DefaultTransport = previous })
}

// The plugin must not copy a large body it has no use for: classifying a
// request costs its headers and metadata, not its payload. Allocation totals,
// unlike resident memory, do not depend on garbage collection timing, so this
// pins the plugin's own share of the memory win exactly. The host's cost of
// encoding the body for the call is outside it. Other goroutines can only add
// to a measurement, so the least of several attempts is the plugin's own cost.
func TestLargeUnusedBodiesAreNotCopied(t *testing.T) {
	const (
		size     = 4 << 20
		attempts = 3
	)
	offline(t)
	m, _ := registeredManager(t, 7, "")
	_, secret, err := m.store.CreateKey(engine.KeySpec{Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	auth := authenticateTest(t, m, pluginapi.FrontendAuthRequest{Method: http.MethodPost, Path: "/v1/chat/completions", Headers: http.Header{"Authorization": {"Bearer " + secret}}})
	body := bytes.Repeat([]byte("x"), size)
	for _, c := range []struct {
		name, method string
		request      func(id string) any
	}{
		{"owned before-auth", pluginabi.MethodRequestInterceptBefore, func(id string) any {
			return pluginapi.RequestInterceptRequest{
				RequestID: id, TraceID: id, RequestedModel: "model", Body: body,
				Metadata: map[string]any{
					coreexecutor.CallerScopeMetadataKey: session.CallerScope(auth.Principal),
					coreexecutor.RequestPathMetadataKey: "/v1/chat/completions",
				},
			}
		}},
		{"native before-auth", pluginabi.MethodRequestInterceptBefore, func(id string) any {
			return pluginapi.RequestInterceptRequest{RequestID: id, TraceID: id, RequestedModel: "model", Body: body}
		}},
		{"after-auth from an older host", pluginabi.MethodRequestInterceptAfter, func(id string) any {
			return pluginapi.RequestInterceptRequest{RequestID: id, Body: body}
		}},
		{"authentication from an older host", pluginabi.MethodFrontendAuthAuthenticate, func(string) any {
			return pluginapi.FrontendAuthRequest{
				Method: http.MethodPost, Path: "/v1/chat/completions", Headers: http.Header{"Authorization": {"Bearer " + secret}},
				Body: body, DecodedBody: body,
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			least := uint64(1<<63 - 1)
			for attempt := range attempts {
				id := fmt.Sprintf("big-%s-%d", c.name, attempt)
				raw := mustJSON(t, c.request(id))
				var before, after runtime.MemStats
				runtime.ReadMemStats(&before)
				out, err := m.HandleCall(c.method, raw)
				runtime.ReadMemStats(&after)
				if err != nil || len(out) == 0 {
					t.Fatalf("call failed: %v %s", err, out)
				}
				least = min(least, after.TotalAlloc-before.TotalAlloc)
				call(t, m, "request.complete", pluginapi.RequestCompletion{RequestID: id, CompletedAt: time.Now()})
			}
			if least > size/8 {
				t.Fatalf("a %d MiB body made the plugin allocate at least %d KiB, want under %d KiB", size>>20, least>>10, size/8>>10)
			}
		})
	}
	if m.store.Health().ActiveRequests != 0 {
		t.Fatal("an admission was not released")
	}
}
