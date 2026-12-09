// SPDX-License-Identifier: Apache-2.0

package admission

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// futureResolverError models a resolver error class that does not exist yet.
// It carries no sentinel, so it must fall through to the unavailable mapping.
type futureResolverError struct{}

func (futureResolverError) Error() string { return "future resolver class" }

func TestIdentityRejectMessage(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{
			name: "unauthenticated keeps the code as message",
			err:  ErrUnauthenticated,
			want: codeUnauthenticated,
		},
		{
			name: "generic resolver error uses shared prose",
			err:  errors.New("resolver exploded"),
			want: identitySourceUnavailableMessage,
		},
		{
			name: "future resolver class uses shared prose",
			err:  futureResolverError{},
			want: identitySourceUnavailableMessage,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := IdentityReject(tc.err)
			if res.Message != tc.want {
				t.Fatalf("IdentityReject(%v).Message = %q, want %q", tc.err, res.Message, tc.want)
			}
		})
	}
}

// TestIdentityRejectEnvelopeMessage exercises the whole path from the resolver
// error through IdentityReject to the written envelope. It fails if
// writeIdentityReject passes res.Code instead of res.Message.
func TestIdentityRejectEnvelopeMessage(t *testing.T) {
	recorder := httptest.NewRecorder()
	(&Handler{}).writeIdentityReject(recorder, errors.New("resolver exploded"))

	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusServiceUnavailable)
	}

	var got struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if got.Error.Code != codeVerificationUnavailable {
		t.Fatalf("error.code = %q, want %q", got.Error.Code, codeVerificationUnavailable)
	}
	if got.Error.Message != identitySourceUnavailableMessage {
		t.Fatalf("error.message = %q, want %q", got.Error.Message, identitySourceUnavailableMessage)
	}
}
