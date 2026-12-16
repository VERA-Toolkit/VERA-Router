// SPDX-License-Identifier: Apache-2.0

package deepseek

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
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

// DecodeResponse decodes a non-streaming Chat Completions response. Unmodeled
// non-null JSON fields do not break decoding but are reported as bounded,
// metadata-only FieldDiagnostics on Response.Diagnostics; they are never
// silently dropped or retained raw. Unknown completion semantics
// (finish_reason, roles, tool-call types) are rejected.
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
	resp.Diagnostics = scanResponseDiagnostics(data)
	return &resp, nil
}

// DecodeRequest strictly decodes a Chat Completions request. Unknown fields are
// rejected: the managed dispatch path sends the caller's original bytes
// verbatim, so the Router must know that the bytes contain only fields it has
// verified and priced. A provider error envelope is refused as an error, not
// treated as a request.
func DecodeRequest(data []byte) (*Request, error) {
	if err := rejectDuplicateJSONKeys(data); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrMalformed, err)
	}
	if err := providerError(data); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var r Request
	if err := dec.Decode(&r); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrMalformed, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("%w: trailing data after request", ErrMalformed)
	}
	if err := r.Validate(); err != nil {
		return nil, err
	}
	return &r, nil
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
// response fields are not rejected by json.Unmarshal; the response scanners
// report them as FieldDiagnostics so they are never silently dropped.
func unmarshal(data []byte, v any) error {
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("%w: %v", ErrMalformed, err)
	}
	return nil
}
