package plugin

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"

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

// requestBodyLocked decodes the body of an owned request only when something
// can use a body of that size: requestBody price conditions or body capture.
// size is the payload length even when the body stays undecoded, so capture can
// still record how large it was. inspected is false when body inspection is off
// by configuration; nothing is read or decoded then. Callers hold m.mu.
func (m *Manager) requestBodyLocked(b lazyBody) (body []byte, size int, inspected bool) {
	if !m.cfg.InspectRequestBody || m.store == nil {
		return nil, 0, false
	}
	size = b.Len()
	if size == 0 || size > m.store.RequestBodyLimit() {
		return nil, size, true
	}
	body, err := b.Decode()
	if err != nil {
		return nil, size, true
	}
	return body, len(body), true
}
