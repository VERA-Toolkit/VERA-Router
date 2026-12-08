// SPDX-License-Identifier: Apache-2.0

package admission

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
)

// This file is the managed-call v1 wire for the two operations this package
// implements: start (P1 admission) and lookup (query by original identity). The
// shapes follow docs/specs/managed-call-v1-wire.md §2/§3; observe and ack are
// intentionally absent. All fields are strict: unknown fields, wrong types,
// duplicate keys, and unsupported version/protocol values are rejected rather
// than silently dropped.
//
// The response envelope is written in full, including the nullable fields this
// slice can never fill (receipt for a miss, ack always null): the wire has no
// optional envelope fields, so an absent-looking field would be a protocol
// change rather than a simplification.

// Call is the decoded logical call identity. Namespace is the scope; generation
// and CallID are canonical lowercase hyphenated UUID v4.
type Call struct {
	Namespace  string
	Generation string
	CallID     string
}

// Binding is the immutable responsibility/resource/assembly reference of a
// start request. The references are carried opaquely: resolving them against a
// trusted source is not implemented in this slice (no such source exists in
// this repository yet), and they are bound into the internal content digest so
// that a change to any of them is a content conflict rather than a new
// admission.
type Binding struct {
	ResponsibilityRef      string
	ResourceArrangementRef string
	AssemblyRef            string
}

// StartRequest is the validated start input. Request holds the decoded
// request_b64 bytes verbatim; this package never parses or executes them.
type StartRequest struct {
	Call     Call
	Protocol string
	Request  []byte
	Binding  Binding
	Deadline *time.Time // nil when the wire deadline is null
}

// LookupRequest is the validated lookup input.
type LookupRequest struct {
	Call Call
	View string
}

// Receipt is the admission receipt returned to the caller and stored with the
// admission row. A receipt records P1 admission only: it is not provider
// execution and not a cost fact.
type Receipt struct {
	ReceiptID  string
	AdmittedAt time.Time
}

// Protocol identifiers this package knows. Only openai-chat is accepted as
// start input: the managed-call v1 wire also names openai-responses, but this
// slice has no Responses capability, so that protocol is refused with
// unsupported_protocol rather than accepted and later found unimplementable.
const (
	protocolOpenAIChat      = "openai-chat"
	protocolOpenAIResponses = "openai-responses"
)

// Wire result values.
const (
	resultAccepted = "accepted"
	resultFound    = "found"
	resultUnknown  = "unknown"
	resultError    = "error"

	availabilityAvailable = "available"
	availabilityUnknown   = "unknown"
	availabilityForbidden = "forbidden"
)

// Wire error codes emitted by this slice. Codes in the frozen §5 closed set
// that this slice cannot emit, because the corresponding path does not exist
// here, are: forbidden, position_conflict, generation_closed, capacity_denied,
// resource_denied and operation_timeout.
const (
	codeInvalidEnvelope         = "invalid_envelope"
	codeUnauthenticated         = "unauthenticated"
	codeBindingConflict         = "binding_conflict"
	codeUnsupportedContract     = "unsupported_contract"
	codeUnsupportedProtocol     = "unsupported_protocol"
	codeRecordingUnavailable    = "recording_unavailable"
	codeVerificationUnavailable = "verification_unavailable"
)

// Knowledge axis values.
const (
	knowledgeCommitted    = "committed"
	knowledgeNotCommitted = "not_committed"
	knowledgeUnknown      = "unknown"
	knowledgeNotStarted   = "not_started"
)

// JSON wire shapes. All fields are mandatory on the wire; nullable fields are
// represented by pointers without omitempty so they always serialize.
type callJSON struct {
	Namespace  string `json:"namespace"`
	Generation string `json:"generation"`
	CallID     string `json:"call_id"`
}

type bindingJSON struct {
	ResponsibilityRef      string `json:"responsibility_ref"`
	ResourceArrangementRef string `json:"resource_arrangement_ref"`
	AssemblyRef            string `json:"assembly_ref"`
}

type startJSON struct {
	Version    int             `json:"version"`
	Call       callJSON        `json:"call"`
	Protocol   string          `json:"protocol"`
	RequestB64 json.RawMessage `json:"request_b64"`
	Binding    bindingJSON     `json:"binding"`
	Deadline   json.RawMessage `json:"deadline"`
}

type lookupJSON struct {
	Version int      `json:"version"`
	Call    callJSON `json:"call"`
	View    string   `json:"view"`
}

type knowledgeJSON struct {
	P1       string `json:"p1"`
	Dispatch string `json:"dispatch"`
	Content  string `json:"content"`
	Cost     string `json:"cost"`
}

type receiptJSON struct {
	ReceiptID  string `json:"receipt_id"`
	AdmittedAt string `json:"admitted_at"`
	Admission  string `json:"admission"`
}

type errorJSON struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ackJSON is declared so ack can serialize as an explicit null. This package
// never produces an ack: ack requires a trusted receiver qualification and
// reliable joint persistence, neither of which is implemented here.
type ackJSON struct{}

type responseJSON struct {
	Version      int           `json:"version"`
	Call         *callJSON     `json:"call"`
	Result       string        `json:"result"`
	Knowledge    knowledgeJSON `json:"knowledge"`
	Receipt      *receiptJSON  `json:"receipt"`
	Availability string        `json:"availability"`
	Ack          *ackJSON      `json:"ack"`
	Error        *errorJSON    `json:"error"`
}

// envelopeError is a wire rejection carrying the closed error code.
type envelopeError struct {
	code string
	err  error
}

func (e *envelopeError) Error() string { return e.err.Error() }
func (e *envelopeError) Unwrap() error { return e.err }

func envelopeErr(code string, err error) error {
	return &envelopeError{code: code, err: err}
}

// envelopeCode extracts the wire error code from err, defaulting to
// invalid_envelope for a plain decode failure.
func envelopeCode(err error) string {
	var e *envelopeError
	if errors.As(err, &e) {
		return e.code
	}
	return codeInvalidEnvelope
}

// decodeStartRequest strictly decodes and validates a start request.
func decodeStartRequest(data []byte) (StartRequest, error) {
	var w startJSON
	if err := decodeEnvelope(data, &w); err != nil {
		return StartRequest{}, err
	}

	if w.Version != 1 {
		return StartRequest{}, envelopeErr(codeUnsupportedContract, fmt.Errorf("version %d is not supported", w.Version))
	}
	call, err := validateCall(w.Call)
	if err != nil {
		return StartRequest{}, err
	}
	switch w.Protocol {
	case protocolOpenAIChat:
	case protocolOpenAIResponses:
		// Named by the wire contract but not implemented: refuse, never accept
		// and then fail later.
		return StartRequest{}, envelopeErr(codeUnsupportedProtocol, errors.New("protocol openai-responses is not implemented"))
	default:
		return StartRequest{}, envelopeErr(codeUnsupportedProtocol, fmt.Errorf("protocol %q is not supported", w.Protocol))
	}
	// request_b64 and deadline are mandatory fields: their absence is rejected,
	// never treated as an empty value or an implicit null.
	if w.RequestB64 == nil {
		return StartRequest{}, envelopeErr(codeInvalidEnvelope, errors.New("request_b64 is required"))
	}
	if w.Deadline == nil {
		return StartRequest{}, envelopeErr(codeInvalidEnvelope, errors.New("deadline is required"))
	}
	if string(w.RequestB64) == "null" {
		return StartRequest{}, envelopeErr(codeInvalidEnvelope, errors.New("request_b64 must be a string, not null"))
	}
	var requestB64 string
	if err := json.Unmarshal(w.RequestB64, &requestB64); err != nil {
		return StartRequest{}, envelopeErr(codeInvalidEnvelope, errors.New("request_b64 must be a string"))
	}
	req, err := base64.StdEncoding.DecodeString(requestB64)
	if err != nil {
		return StartRequest{}, envelopeErr(codeInvalidEnvelope, fmt.Errorf("request_b64: %w", err))
	}
	binding, err := validateBinding(w.Binding)
	if err != nil {
		return StartRequest{}, err
	}
	deadline, err := validateDeadline(w.Deadline)
	if err != nil {
		return StartRequest{}, err
	}
	return StartRequest{
		Call:     call,
		Protocol: w.Protocol,
		Request:  req,
		Binding:  binding,
		Deadline: deadline,
	}, nil
}

// decodeLookupRequest strictly decodes and validates a lookup request.
func decodeLookupRequest(data []byte) (LookupRequest, error) {
	var w lookupJSON
	if err := decodeEnvelope(data, &w); err != nil {
		return LookupRequest{}, err
	}
	if w.Version != 1 {
		return LookupRequest{}, envelopeErr(codeUnsupportedContract, fmt.Errorf("version %d is not supported", w.Version))
	}
	if w.View != "summary" {
		return LookupRequest{}, envelopeErr(codeUnsupportedContract, fmt.Errorf("view %q is not supported", w.View))
	}
	call, err := validateCall(w.Call)
	if err != nil {
		return LookupRequest{}, err
	}
	return LookupRequest{Call: call, View: w.View}, nil
}

func validateCall(w callJSON) (Call, error) {
	if w.Namespace == "" {
		return Call{}, envelopeErr(codeInvalidEnvelope, errors.New("call.namespace is empty"))
	}
	gen, err := validateUUID(w.Generation)
	if err != nil {
		return Call{}, envelopeErr(codeInvalidEnvelope, fmt.Errorf("call.generation: %w", err))
	}
	cid, err := validateUUID(w.CallID)
	if err != nil {
		return Call{}, envelopeErr(codeInvalidEnvelope, fmt.Errorf("call.call_id: %w", err))
	}
	return Call{Namespace: w.Namespace, Generation: gen, CallID: cid}, nil
}

func validateBinding(w bindingJSON) (Binding, error) {
	if w.ResponsibilityRef == "" || w.ResourceArrangementRef == "" || w.AssemblyRef == "" {
		return Binding{}, envelopeErr(codeInvalidEnvelope, errors.New("binding refs must all be non-empty"))
	}
	return Binding{
		ResponsibilityRef:      w.ResponsibilityRef,
		ResourceArrangementRef: w.ResourceArrangementRef,
		AssemblyRef:            w.AssemblyRef,
	}, nil
}

// deadlineLayout is the exact wire form: UTC RFC3339 with millisecond
// precision and a trailing Z.
const deadlineLayout = "2006-01-02T15:04:05.000Z"

// validateDeadline accepts a JSON null or a UTC RFC3339 millisecond timestamp.
// Only the canonical millisecond form is accepted; a timestamp without
// millisecond precision or without a trailing Z is rejected.
func validateDeadline(raw json.RawMessage) (*time.Time, error) {
	if string(raw) == "null" {
		return nil, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, envelopeErr(codeInvalidEnvelope, errors.New("deadline must be null or a string"))
	}
	t, err := time.Parse(deadlineLayout, s)
	if err != nil {
		return nil, envelopeErr(codeInvalidEnvelope, fmt.Errorf("deadline must be UTC RFC3339 with millisecond precision: %w", err))
	}
	return &t, nil
}

// decodeEnvelope decodes data into v with the wire strictness rules: duplicate
// JSON keys and unknown fields are rejected, numbers are not accepted as
// booleans or vice versa, and trailing data is rejected.
func decodeEnvelope(data []byte, v any) error {
	if err := rejectDuplicateKeys(data); err != nil {
		return envelopeErr(codeInvalidEnvelope, err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		return envelopeErr(codeInvalidEnvelope, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return envelopeErr(codeInvalidEnvelope, errors.New("trailing data after JSON value"))
	}
	return nil
}

// rejectDuplicateKeys walks the JSON token stream and rejects any object that
// repeats a key. It is independent of the struct decode so it catches
// duplicates even when the target type does not.
func rejectDuplicateKeys(data []byte) error {
	type frame struct {
		isObj   bool
		keys    map[string]struct{}
		needKey bool
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var stack []frame
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case json.Delim:
			switch t {
			case '{':
				stack = append(stack, frame{isObj: true, keys: map[string]struct{}{}, needKey: true})
			case '[':
				stack = append(stack, frame{isObj: false})
			case '}', ']':
				stack = stack[:len(stack)-1]
				if len(stack) > 0 && stack[len(stack)-1].isObj {
					stack[len(stack)-1].needKey = true
				}
			}
		case string:
			top := len(stack) - 1
			if top >= 0 && stack[top].isObj {
				if stack[top].needKey {
					if _, dup := stack[top].keys[t]; dup {
						return fmt.Errorf("duplicate JSON key %q", t)
					}
					stack[top].keys[t] = struct{}{}
					stack[top].needKey = false
				} else {
					stack[top].needKey = true
				}
			}
		case json.Number, bool, nil:
			if top := len(stack) - 1; top >= 0 && stack[top].isObj {
				stack[top].needKey = true
			}
		}
	}
}

func callToJSON(c Call) *callJSON {
	return &callJSON{Namespace: c.Namespace, Generation: c.Generation, CallID: c.CallID}
}

func receiptToJSON(r Receipt, admission string) *receiptJSON {
	return &receiptJSON{
		ReceiptID:  r.ReceiptID,
		AdmittedAt: r.AdmittedAt.UTC().Format(deadlineLayout),
		Admission:  admission,
	}
}

// knowledgeAllUnknown is the four-axis knowledge used where nothing is known.
// It is deliberately not used for a committed P1: p1 knowledge is reported
// separately from the other three axes.
func knowledgeAllUnknown() knowledgeJSON {
	return knowledgeJSON{
		P1:       knowledgeUnknown,
		Dispatch: knowledgeUnknown,
		Content:  knowledgeUnknown,
		Cost:     knowledgeUnknown,
	}
}

// ParseStartRequest strictly decodes a managed-call start envelope. It is
// exported for the development-only model-chain entry point, which re-submits
// the same envelope to prove it carries the exact admitted bytes; both paths
// share one strict decoder so they cannot drift.
func ParseStartRequest(data []byte) (StartRequest, error) {
	return decodeStartRequest(data)
}

// ParseCall strictly decodes one managed-call identity object. The
// development-only stop operation shares the wire identity shape with start.
func ParseCall(data []byte) (Call, error) {
	var w callJSON
	if err := decodeEnvelope(data, &w); err != nil {
		return Call{}, err
	}
	return validateCall(w)
}

// ContentDigest returns the internal content digest of a start request. It is
// exported so the development dispatch path can compare re-submitted bytes
// against the committed admission without re-implementing the digest.
func ContentDigest(req StartRequest) [32]byte {
	return contentSHA256(req)
}

// EnvelopeStatus maps a wire decode rejection to its HTTP status.
func EnvelopeStatus(err error) int {
	return envelopeStatus(err)
}

// EnvelopeCode returns the closed wire error code for a wire decode rejection.
func EnvelopeCode(err error) string {
	return envelopeCode(err)
}

// ---- wire leaves shared with the development-only model-chain entry point ----
//
// The development-only model-chain operations extend the managed-call surface;
// they are not a second wire. They carry the same identity, error and four-axis
// knowledge objects, so those leaves are exported from this boundary instead of
// being copied: one definition keeps the two entry points from drifting.

// CallJSON is the managed-call v1 identity object.
type CallJSON = callJSON

// ErrorJSON is the managed-call v1 error object.
type ErrorJSON = errorJSON

// KnowledgeJSON is the managed-call v1 four-axis knowledge object.
type KnowledgeJSON = knowledgeJSON

// CallToJSON encodes a decoded call as the wire identity object.
func CallToJSON(c Call) *CallJSON {
	return callToJSON(c)
}

// KnowledgeAllUnknown returns the four-axis knowledge used where nothing is
// known.
func KnowledgeAllUnknown() KnowledgeJSON {
	return knowledgeAllUnknown()
}
