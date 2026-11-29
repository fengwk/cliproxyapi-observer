package plugin

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// borrowedMethods are the calls whose handlers are finished with the request
// buffer when they return: whatever they keep is a fresh copy. The native entry
// lets them read the host buffer in place instead of copying a payload that can
// be tens of MiB. A handler that keeps any part of its request must not be
// listed; TestBorrowedRequestsAreNotRetained enforces that for every entry.
var borrowedMethods = map[string]bool{
	pluginabi.MethodFrontendAuthAuthenticate: true,
	pluginabi.MethodRequestInterceptBefore:   true,
	pluginabi.MethodRequestInterceptAfter:    true,
}

// BorrowsRequest reports whether method may run on the host's own request
// buffer, which stays valid only until the call returns.
func BorrowsRequest(method string) bool { return borrowedMethods[method] }

// interceptRequest is the host RequestInterceptRequest with Body kept as an
// undecoded view of the RPC buffer. The outer Body field shadows the embedded
// one, so encoding/json neither Base64-decodes nor allocates the payload while
// the request is classified. Nothing may keep Body after the call returns: it
// aliases the host-owned request buffer.
type interceptRequest struct {
	pluginapi.RequestInterceptRequest
	Body lazyBody `json:"Body"`
}

// authRequest is the same view for frontend authentication, which never reads
// either body. Older hosts still send them.
type authRequest struct {
	pluginapi.FrontendAuthRequest
	Body        lazyBody `json:"Body"`
	DecodedBody lazyBody `json:"DecodedBody"`
}

var errInvalidBody = errors.New("invalid request body encoding")

// lazyBody holds the JSON token of a []byte field (a Base64 string or null).
type lazyBody struct {
	token []byte // the full JSON token, quotes included
}

func (b *lazyBody) UnmarshalJSON(data []byte) error {
	if bytes.Equal(data, []byte("null")) {
		b.token = nil
		return nil
	}
	if len(data) < 2 || data[0] != '"' || data[len(data)-1] != '"' {
		return errInvalidBody
	}
	// encoding/json hands over a view of its input; keep the view, not a copy.
	b.token = data
	return nil
}

func (b lazyBody) encoded() []byte {
	if len(b.token) < 2 {
		return nil
	}
	return b.token[1 : len(b.token)-1]
}

// Len returns the decoded payload length without decoding it.
func (b lazyBody) Len() int {
	enc := b.encoded()
	if len(enc) == 0 {
		return 0
	}
	n := base64.StdEncoding.DecodedLen(len(enc))
	if bytes.IndexByte(enc, '\\') >= 0 {
		// Escaped Base64 is legal JSON but never produced by the host; the
		// upper bound is enough for a size decision.
		return n
	}
	for i := len(enc) - 1; i >= 0 && enc[i] == '='; i-- {
		n--
	}
	return n
}

// Decode returns a fresh copy of the payload.
func (b lazyBody) Decode() ([]byte, error) {
	enc := b.encoded()
	if len(enc) == 0 {
		return nil, nil
	}
	if bytes.IndexByte(enc, '\\') >= 0 {
		var out []byte
		if err := json.Unmarshal(b.token, &out); err != nil {
			return nil, err
		}
		return out, nil
	}
	out := make([]byte, base64.StdEncoding.DecodedLen(len(enc)))
	n, err := base64.StdEncoding.Decode(out, enc)
	if err != nil {
		return nil, err
	}
	return out[:n], nil
}

// Reader streams the decoded payload straight from the borrowed token, so
// reading it allocates a small fixed buffer instead of a copy of the body. It
// reads the host's request buffer: use it only before the host call returns.
// A malformed payload surfaces as a read error.
func (b lazyBody) Reader() io.Reader {
	enc := b.encoded()
	if len(enc) == 0 {
		return bytes.NewReader(nil)
	}
	if bytes.IndexByte(enc, '\\') >= 0 {
		// Escaped Base64 is legal JSON but never produced by the host; take the
		// copying path for it.
		out, err := b.Decode()
		if err != nil {
			return failedReader{err}
		}
		return bytes.NewReader(out)
	}
	return base64.NewDecoder(base64.StdEncoding, bytes.NewReader(enc))
}

type failedReader struct{ err error }

func (r failedReader) Read([]byte) (int, error) { return 0, r.err }

// requestBody is what Observer may use of one owned request's body. Only the
// parts a configured feature can use are produced; the rest stays in the host
// buffer, so a large body is never copied for nothing.
type requestBody struct {
	// Size is the payload length, known without decoding anything. Capture
	// records it for a body that was too large to keep.
	Size int
	// Inspected is false when inspect_request_body turned bodies off: nothing
	// was read, and capture keeps headers only.
	Inspected bool
	// Snapshot streams the payload for requestBody price conditions. It is nil
	// when no condition can evaluate a payload of this size. It reads the host
	// buffer, so it is valid only until the host call returns.
	Snapshot io.Reader
	// Capture is a decoded copy for body capture. It is nil unless capture
	// stores bodies of this size, which the capture settings bound.
	Capture []byte
}

// requestBodyLocked prepares the body of an owned request for the features that
// can use a body of that size. Callers hold m.mu.
func (m *Manager) requestBodyLocked(b lazyBody) requestBody {
	if !m.cfg.InspectRequestBody || m.store == nil {
		return requestBody{}
	}
	rb := requestBody{Size: b.Len(), Inspected: true}
	if rb.Size == 0 {
		return rb
	}
	if rb.Size <= m.store.ConditionBodyLimit() {
		rb.Snapshot = b.Reader()
	}
	if rb.Size <= m.store.CaptureBodyLimit() {
		// A body that fails to decode is simply not captured.
		rb.Capture, _ = b.Decode()
	}
	return rb
}
