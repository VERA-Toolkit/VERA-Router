// SPDX-License-Identifier: Apache-2.0

package deepseek

import (
	"encoding/json"
	"fmt"
)

// EncodeRequest validates r and marshals it to JSON. The output contains only
// the fields declared on Request, so fields outside the verified whitelist are
// never sent.
func EncodeRequest(r *Request) ([]byte, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	return json.Marshal(r)
}

// DecodeResponse decodes a non-streaming Chat Completions response. Unknown
// JSON fields are ignored for forward compatibility; unknown completion
// semantics (finish_reason, roles, tool-call types) are rejected.
func DecodeResponse(data []byte) (*Response, error) {
	if err := providerError(data); err != nil {
		return nil, err
	}
	var resp Response
	if err := unmarshal(data, &resp); err != nil {
		return nil, err
	}
	if err := resp.Validate(); err != nil {
		return nil, err
	}
	return &resp, nil
}

// providerError returns the provider error if data is an error envelope, or
// nil if data is a valid payload that is not an error envelope.
func providerError(data []byte) error {
	var shape map[string]json.RawMessage
	if err := unmarshal(data, &shape); err != nil {
		return err
	}
	if _, ok := shape["error"]; !ok {
		return nil
	}
	var env struct {
		Error *ErrorObject `json:"error"`
	}
	if err := unmarshal(data, &env); err != nil {
		return err
	}
	if env.Error == nil {
		return fmt.Errorf("%w: error field present but null", ErrMalformed)
	}
	return fmt.Errorf("%w: %s", ErrProvider, env.Error.Message)
}

// unmarshal decodes data and wraps any JSON error as ErrMalformed. Unknown
// fields are not rejected: provider payloads decode forward-compatibly.
func unmarshal(data []byte, v any) error {
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("%w: %v", ErrMalformed, err)
	}
	return nil
}
