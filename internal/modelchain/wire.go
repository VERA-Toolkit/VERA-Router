// SPDX-License-Identifier: Apache-2.0

package modelchain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"

	"github.com/VERA-Toolkit/VERA-Router/internal/admission"
)

// Paths of the development-only model-chain operations. They are additions on
// the managed-call surface, not a generic Chat Completions proxy: there is no
// /chat/completions route and no path may send a provider request except
// dispatch.
const (
	DispatchPath = "/vera/managed/v1/calls/dispatch"
	StopPath     = "/vera/managed/v1/calls/stop"
)

// maxBodyBytes bounds a control request body. Anything larger is rejected
// before parsing.
const maxBodyBytes = 1 << 20 // 1 MiB

// Closed local error codes used by the development-only model-chain
// operations. They extend, and do not rewrite, the frozen managed-call v1
// closed set: dispatch and stop are not part of that frozen wire.
const (
	codeNotAdmitted            = "not_admitted"
	codeDispatchConflict       = "dispatch_conflict"
	codeConfigurationAvailable = "configuration_unavailable"
	codeUnsupportedContract    = "unsupported_contract"
	codeRecordingUnavailable   = "recording_unavailable"
	codeInvalidEnvelope        = "invalid_envelope"
)

// Stop result values. stop_requested only means the cancel was accepted; it
// never claims the provider stopped, and it never claims a settled cost.
const (
	StopRequested       = "stop_requested"
	StopAlreadyFinished = "already_finished"
	StopUnknown         = "unknown"
)

// StopResult is the outcome of a minimal Stop. Knowledge reports only what is
// actually known; an already-finished call keeps its recorded terminal
// knowledge and is never rewritten into a stopped result.
type StopResult struct {
	Result       string
	Knowledge    Knowledge
	Availability string
}

type stopJSON struct {
	Version int             `json:"version"`
	Call    json.RawMessage `json:"call"`
}

// decodeStopRequest strictly decodes a stop control body. Unknown fields,
// missing fields, trailing data and a non-1 version are rejected.
func decodeStopRequest(data []byte) (admission.Call, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var w stopJSON
	if err := dec.Decode(&w); err != nil {
		return admission.Call{}, fmt.Errorf("invalid stop envelope: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return admission.Call{}, errors.New("trailing data after stop envelope")
	}
	if w.Version != 1 {
		return admission.Call{}, fmt.Errorf("version %d is not supported", w.Version)
	}
	if w.Call == nil {
		return admission.Call{}, errors.New("call is required")
	}
	return admission.ParseCall(w.Call)
}

// rejectionJSON is the pre-stream JSON error envelope. It keeps the managed
// nullable-field discipline (receipt/ack explicitly null) while naming a
// local, documented dispatch/stop error code.
type rejectionJSON struct {
	Version      int        `json:"version"`
	Call         *callJSON  `json:"call"`
	Result       string     `json:"result"`
	Knowledge    Knowledge  `json:"knowledge"`
	Availability string     `json:"availability"`
	Receipt      *struct{}  `json:"receipt"`
	Ack          *struct{}  `json:"ack"`
	Error        *errorJSON `json:"error"`
}

type stopResponseJSON struct {
	Version      int        `json:"version"`
	Call         *callJSON  `json:"call"`
	Result       string     `json:"result"`
	Knowledge    Knowledge  `json:"knowledge"`
	Availability string     `json:"availability"`
	Receipt      *struct{}  `json:"receipt"`
	Ack          *struct{}  `json:"ack"`
	Error        *errorJSON `json:"error"`
}

// requireJSONContentType is the managed-call media-type rule.
func requireJSONContentType(r *http.Request) bool {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && mt == "application/json"
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
