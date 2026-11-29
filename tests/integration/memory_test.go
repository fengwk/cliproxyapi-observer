//go:build integration

package integration

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	// memoryBodyBytes is large enough that body copies dominate everything else
	// the host does, and small enough to keep the suite fast.
	memoryBodyBytes = 48 << 20
	// memorySamples fresh hosts per configuration. The host's own peak moves by
	// about the request size with garbage collection timing, so one sample says
	// little. Timing only ever adds memory to a configuration, while a body copy
	// adds it every time: a configuration counts at its least sample, the
	// baseline at its median.
	memorySamples = 3
	// Allow for the host encoding the before-auth body, which is needed for
	// pricing and capture. Peak RSS varies with host version and GC timing.
	memoryLimit = 2.5
)

// supportsBodyOmission checks whether the host can omit both unused bodies.
// CPA_EXPECT_REQUEST_BODY_OMISSION can require an expected capability so the
// memory test cannot silently skip a host that should support it.
func supportsBodyOmission(t *testing.T, h *harness) bool {
	t.Helper()
	var got struct {
		RequestBodyOmission bool `json:"request_body_omission"`
	}
	h.api(t, http.MethodGet, "/health", nil, http.StatusOK, &got)
	if raw, configured := os.LookupEnv("CPA_EXPECT_REQUEST_BODY_OMISSION"); configured {
		want, err := strconv.ParseBool(raw)
		if err != nil || raw != strconv.FormatBool(want) {
			t.Fatalf("CPA_EXPECT_REQUEST_BODY_OMISSION must be exactly true or false, got %q", raw)
		}
		if got.RequestBodyOmission != want {
			t.Fatalf("CPA request_body_omission = %t, want %t (CPA_EXPECT_REQUEST_BODY_OMISSION=%s)", got.RequestBodyOmission, want, raw)
		}
	}
	return got.RequestBodyOmission
}

// procKiB reads one kB field of /proc/<pid>/status.
func procKiB(t *testing.T, pid int, field string) int64 {
	t.Helper()
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		t.Fatalf("read process status: %v", err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if fields := strings.Fields(line); len(fields) >= 2 && fields[0] == field+":" {
			value, err := strconv.ParseInt(fields[1], 10, 64)
			if err != nil {
				t.Fatalf("%s: %v", line, err)
			}
			return value
		}
	}
	t.Fatalf("no %s in process status", field)
	return 0
}

// resetPeak restarts the process's peak resident memory (VmHWM) at its current
// size. Without it the startup peak would hide a small request.
func resetPeak(t *testing.T, pid int) {
	t.Helper()
	if err := os.WriteFile(fmt.Sprintf("/proc/%d/clear_refs", pid), []byte("5"), 0); err != nil {
		t.Skipf("peak resident memory cannot be reset here: %v", err)
	}
	if hwm, rss := procKiB(t, pid, "VmHWM"), procKiB(t, pid, "VmRSS"); hwm-rss > 1024 {
		t.Skipf("peak resident memory was not reset (VmHWM %d kB, VmRSS %d kB)", hwm, rss)
	}
}

// peakGrowthKiB starts a fresh host, sends one request and returns how far the
// host's peak resident memory rose above its size just before it.
func peakGrowthKiB(t *testing.T, opts hostOptions, observerKey bool, body []byte) int64 {
	t.Helper()
	h := newHarnessWith(t, opts)
	defer h.Stop()
	h.mock.allowAnyPrompt()
	secret := clientKey
	if observerKey {
		secret = h.createKey(t, validSpec()).Secret
	}
	pid := h.cmd.Process.Pid
	resetPeak(t, pid)
	before := procKiB(t, pid, "VmRSS")
	status, response, err := h.rawRequest(http.MethodPost, "/v1/chat/completions", body, map[string]string{"Authorization": "Bearer " + secret})
	if err != nil || status != http.StatusOK {
		t.Fatalf("large request: status %d err %v body %s", status, err, truncate(response, 300))
	}
	growth := procKiB(t, pid, "VmHWM") - before
	// The upstream must have received the whole request, or the measurement
	// would describe a different (cheaper) request.
	calls := h.mock.callsSnapshot()
	if len(calls) != 1 || len(calls[0].Body) < len(body)*9/10 {
		t.Fatalf("upstream received %d calls, want one near %d bytes", len(calls), len(body))
	}
	return growth
}

// A very large request must cost the host little more with Observer loaded than
// without it, for native CPA Keys and Observer Keys alike. The comparison is
// against the same host and route with the plugin disabled, so the limit does
// not depend on the host version's own appetite for memory. Hosts below
// schema 8 still send some request bodies to the plugin whatever it declares,
// so there is nothing to measure on them.
func TestObserverAddsLittlePeakMemoryForLargeRequests(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("peak resident memory is read from /proc")
	}
	probe := newHarness(t)
	omitsUnusedBodies := supportsBodyOmission(t, probe)
	probe.Stop()
	if !omitsUnusedBodies {
		t.Skip("host plugin schema is below 8: it still sends request bodies to Observer's authentication hook")
	}
	body := chatBodyWithPrompt(false, strings.Repeat("0123456789abcdef", memoryBodyBytes/16))
	samples := func(name string, opts hostOptions, observerKey bool) []int64 {
		growth := make([]int64, memorySamples)
		mib := make([]int64, memorySamples)
		for i := range growth {
			growth[i] = peakGrowthKiB(t, opts, observerKey, body)
			mib[i] = growth[i] >> 10
		}
		t.Logf("%s: peak growth samples %v MiB", name, mib)
		return growth
	}
	baselineSamples := samples("no plugin", hostOptions{PluginDisabled: true}, false)
	slices.Sort(baselineSamples)
	baseline := baselineSamples[len(baselineSamples)/2]
	for _, c := range []struct {
		name        string
		observerKey bool
	}{
		{"native Key", false},
		{"Observer Key", true},
	} {
		extra := slices.Min(samples(c.name, defaultHostOptions(), c.observerKey)) - baseline
		t.Logf("%s: Observer adds %d MiB (%.2f x the %d MiB request, limit %.2f x)",
			c.name, extra>>10, float64(extra)*1024/float64(len(body)), len(body)>>20, memoryLimit)
		if budget := int64(memoryLimit * float64(len(body)) / 1024); extra > budget {
			t.Errorf("%s: Observer adds %d MiB of peak memory to a %d MiB request, limit %d MiB", c.name, extra>>10, len(body)>>20, budget>>10)
		}
	}
}

func gzipBody(t *testing.T, raw []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	zw := gzip.NewWriter(&out)
	if _, err := zw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// Observer no longer receives the body while authenticating, so the host's own
// request-size limit is what bounds a compressed body for an Observer Key, the
// same as for a native Key. This pins that assumption to the real host: a small
// compressed request still works, and one that inflates past the limit is
// refused before it reaches the upstream.
func TestCompressedBodyLimitCoversObserverKeys(t *testing.T) {
	const limit = 64 << 10
	h := newHarnessWith(t, hostOptions{MaxRequestBodyBytes: limit})
	h.mock.allowAnyPrompt()
	observerKey := h.createKey(t, validSpec()).Secret
	post := func(secret string, raw []byte) int {
		t.Helper()
		status, _, err := h.rawRequest(http.MethodPost, "/v1/chat/completions", gzipBody(t, raw), map[string]string{
			"Authorization": "Bearer " + secret, "Content-Encoding": "gzip",
		})
		if err != nil {
			t.Fatal(err)
		}
		return status
	}
	small := chatBodyWithPrompt(false, "compressed-observer")
	if status := post(clientKey, small); status == http.StatusBadRequest {
		t.Skip("host does not decode gzip request bodies")
	}
	large := chatBodyWithPrompt(false, strings.Repeat("a", 4*limit))
	for _, c := range []struct{ name, secret string }{{"native Key", clientKey}, {"Observer Key", observerKey}} {
		if status := post(c.secret, small); status != http.StatusOK {
			t.Errorf("%s: small compressed request status %d, want 200", c.name, status)
		}
		before := h.mock.callCount()
		if status := post(c.secret, large); status != http.StatusRequestEntityTooLarge {
			t.Errorf("%s: compressed request inflating past the limit status %d, want 413", c.name, status)
		}
		if got := h.mock.callCount(); got != before {
			t.Errorf("%s: refused request reached the upstream", c.name)
		}
	}
}

// largeChatBodyWithPriority is a many-message chat request of about size bytes
// whose pricing field sits at the very end, so a scan must read all of it.
func largeChatBodyWithPriority(priority string, size int) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, `{"model":%q,"messages":[`, modelName)
	chunk := strings.Repeat("0123456789abcdef", 1280) // 20 KiB
	for b.Len() < size {
		fmt.Fprintf(&b, `{"role":"user","content":%q},`, chunk)
	}
	fmt.Fprintf(&b, `{"role":"user","content":%q}],"stream":false,"metadata":{"priority":%q}}`, upstreamPrompt, priority)
	return b.Bytes()
}

// A requestBody price condition is decided correctly on a body far larger than
// anything Observer holds at once, wherever the field sits in it. The plugin
// streams the Base64 payload the real host sends instead of decoding it first,
// so this ties that scan to the host's actual encoding.
func TestRequestBodyConditionOnLargeBodyThroughRealHost(t *testing.T) {
	h := newHarness(t)
	h.mock.allowAnyPrompt()
	created := h.createKey(t, validSpec())
	known := make(map[string]struct{})
	baseline := acceptanceInferAndAwait(t, h, created.Secret, known)

	fast := acceptanceRequestBody{Path: "/metadata/priority", Equals: "fast"}
	acceptancePutPricing(t, h, acceptancePricing{
		Auto: false, Source: "models_dev_v2",
		Prices: []acceptancePrice{{Model: baseline.Model, Provider: baseline.Provider, Definition: acceptanceDefinition{
			Base: acceptanceRatesAll(1_000_000),
			Overrides: []acceptanceOverride{{
				ID: "fast-input", When: acceptanceCondition{RequestBody: &fast},
				Rates: acceptanceRatePatch{Input: acceptanceInt64(3_000_000)},
			}},
			Multipliers: []acceptanceMultiplier{{
				ID: "fast-factor", When: acceptanceCondition{RequestBody: &fast},
				Factors: acceptanceFactors{Input: acceptanceString("2")},
			}},
		}}},
	})

	const size = 6 << 20
	// Same prices and tokens as TestRequestBodyConditionalPricing: 45 when the
	// condition matches, 15 when it does not.
	matched := acceptanceInferRawAndAwait(t, h, created.Secret, largeChatBodyWithPriority("fast", size), known)
	acceptanceAssertTokens(t, matched)
	acceptanceAssertCost(t, matched, 45, "manual")
	missed := acceptanceInferRawAndAwait(t, h, created.Secret, largeChatBodyWithPriority("slow", size), known)
	acceptanceAssertTokens(t, missed)
	acceptanceAssertCost(t, missed, 15, "manual")
}
