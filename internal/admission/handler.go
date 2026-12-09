// SPDX-License-Identifier: Apache-2.0

package admission

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
)

// maxRequestBodyBytes bounds a managed-call request body. Anything larger is
// rejected as invalid_envelope before parsing.
const maxRequestBodyBytes = 1 << 20 // 1 MiB

// Paths of the managed-call v1 envelope this handler serves.
const (
	startPath  = "/vera/managed/v1/calls"
	lookupPath = "/vera/managed/v1/calls/lookup"
)

// Handler serves the managed-call v1 start and lookup operations. It resolves
// the caller identity before parsing the body, then maps the service result to
// the wire response.
//
// The resolved identity gates authentication only: this slice stores no subject
// and performs no ownership or existence-trimming check, so a successful
// resolution is not an authorization decision.
type Handler struct {
	svc     *Service
	resolve IdentityResolver
}

// NewHandler builds the managed-call routes. resolve is how the authenticated
// identity enters; when nil the fail-closed ContextIdentity default is used, so
// the default construction rejects every request and never admits anonymously.
func NewHandler(svc *Service, resolve IdentityResolver) http.Handler {
	if resolve == nil {
		resolve = ContextIdentity
	}
	h := &Handler{svc: svc, resolve: resolve}
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+startPath, h.handleStart)
	mux.HandleFunc("POST "+lookupPath, h.handleLookup)
	return mux
}

func (h *Handler) handleStart(w http.ResponseWriter, r *http.Request) {
	if _, err := h.resolve(r.Context(), r); err != nil {
		h.writeIdentityReject(w, err)
		return
	}
	if !RequireJSONContentType(r) {
		h.writeEnvelopeReject(w, http.StatusBadRequest, codeInvalidEnvelope, nil)
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBodyBytes))
	if err != nil {
		h.writeEnvelopeReject(w, http.StatusBadRequest, codeInvalidEnvelope, nil)
		return
	}
	req, err := decodeStartRequest(body)
	if err != nil {
		h.writeEnvelopeReject(w, envelopeStatus(err), envelopeCode(err), nil)
		return
	}

	res, err := h.svc.Admit(r.Context(), req)
	switch {
	case err == nil:
		h.writeAccepted(w, req.Call, res)
	case errors.Is(err, ErrBindingConflict):
		h.writeConflict(w, req.Call)
	case errors.Is(err, ErrReadUnavailable):
		h.writeRecordingReject(w, req.Call, knowledgeUnknown)
	case errors.Is(err, ErrReceiptUnavailable):
		h.writeRecordingReject(w, req.Call, knowledgeUnknown)
	case errors.As(err, new(*Indeterminate)):
		h.writeIndeterminate(w, req.Call, err)
	default:
		h.writeRecordingReject(w, req.Call, knowledgeNotCommitted)
	}
}

func (h *Handler) handleLookup(w http.ResponseWriter, r *http.Request) {
	if _, err := h.resolve(r.Context(), r); err != nil {
		h.writeIdentityReject(w, err)
		return
	}
	if !RequireJSONContentType(r) {
		h.writeEnvelopeReject(w, http.StatusBadRequest, codeInvalidEnvelope, nil)
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBodyBytes))
	if err != nil {
		h.writeEnvelopeReject(w, http.StatusBadRequest, codeInvalidEnvelope, nil)
		return
	}
	req, err := decodeLookupRequest(body)
	if err != nil {
		h.writeEnvelopeReject(w, envelopeStatus(err), envelopeCode(err), nil)
		return
	}

	res, err := h.svc.Lookup(r.Context(), req)
	switch {
	case err == nil && res.Found:
		h.writeFound(w, req.Call, res)
	case err == nil:
		h.writeUnknown(w, req.Call)
	default:
		h.writeRecordingReject(w, req.Call, knowledgeUnknown)
	}
}

// RequireJSONContentType reports whether the request carries the
// application/json media type required by the managed-call v1 wire. It is
// exported so the development-only model-chain entry point enforces the same
// media-type rule instead of copying it.
func RequireJSONContentType(r *http.Request) bool {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && mt == "application/json"
}

// ---- response writers ----

// WriteJSON writes v as the JSON body of a wire response. It is exported so the
// development-only model-chain entry point shares this serialization and its
// internal-error behavior instead of copying them.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// IdentityRejectResult is the shared resolver-error rejection shape: the wire
// status, the closed wire error code, the availability axis, and the human
// message that accompanies the code in the error envelope.
type IdentityRejectResult struct {
	Status       int
	Code         string
	Availability string
	Message      string
}

// identitySourceUnavailableMessage is the single shared prose sentence used
// when the identity source could not be consulted.
const identitySourceUnavailableMessage = "the identity source could not be consulted"

// IdentityReject maps a resolver error to the shared rejection shape: the
// unauthenticated case keeps the closed 401 code, while any other resolver
// error means the identity source could not be consulted and is reported as
// verification_unavailable, never as anonymous. Both shapes disclose no object
// existence. It is exported so the development-only model-chain entry point
// classifies resolver errors identically, including the error message.
func IdentityReject(err error) IdentityRejectResult {
	if errors.Is(err, ErrUnauthenticated) {
		return IdentityRejectResult{
			Status:       http.StatusUnauthorized,
			Code:         codeUnauthenticated,
			Availability: availabilityForbidden,
			Message:      codeUnauthenticated,
		}
	}
	return IdentityRejectResult{
		Status:       http.StatusServiceUnavailable,
		Code:         codeVerificationUnavailable,
		Availability: availabilityUnknown,
		Message:      identitySourceUnavailableMessage,
	}
}

// writeIdentityReject writes the rejection for a resolver error.
func (h *Handler) writeIdentityReject(w http.ResponseWriter, err error) {
	res := IdentityReject(err)
	h.writeAuthShaped(w, res.Status, res.Code, res.Availability, res.Message)
}

// writeAuthShaped writes a rejection that discloses no object existence:
// call=null, four-axis unknown, and the given availability.
func (h *Handler) writeAuthShaped(w http.ResponseWriter, status int, code, availability, message string) {
	resp := baseResponse(resultError, nil, knowledgeAllUnknown(), availability)
	resp.Error = &errorJSON{Code: code, Message: message}
	WriteJSON(w, status, resp)
}

// writeEnvelopeReject writes an envelope/domain rejection. call is echoed when
// it is known and null otherwise.
func (h *Handler) writeEnvelopeReject(w http.ResponseWriter, status int, code string, call *Call) {
	var cj *callJSON
	if call != nil {
		cj = callToJSON(*call)
	}
	resp := baseResponse(resultError, cj, knowledgeAllUnknown(), availabilityUnknown)
	resp.Error = &errorJSON{Code: code, Message: code}
	WriteJSON(w, status, resp)
}

func (h *Handler) writeAccepted(w http.ResponseWriter, call Call, res AdmitResult) {
	status := http.StatusCreated
	if res.Admission == AdmissionExisting {
		status = http.StatusOK
	}
	resp := baseResponse(resultAccepted, callToJSON(call),
		knowledgeJSON{P1: knowledgeCommitted, Dispatch: knowledgeNotStarted, Content: knowledgeNotStarted, Cost: knowledgeNotStarted},
		availabilityAvailable)
	resp.Receipt = receiptToJSON(res.Receipt, string(res.Admission))
	WriteJSON(w, status, resp)
}

func (h *Handler) writeFound(w http.ResponseWriter, call Call, res LookupResult) {
	resp := baseResponse(resultFound, callToJSON(call),
		knowledgeJSON{P1: knowledgeCommitted, Dispatch: knowledgeNotStarted, Content: knowledgeNotStarted, Cost: knowledgeNotStarted},
		availabilityAvailable)
	resp.Receipt = receiptToJSON(res.Receipt, string(AdmissionExisting))
	WriteJSON(w, http.StatusOK, resp)
}

// writeUnknown reports a lookup miss with no existence or not-committed claim.
func (h *Handler) writeUnknown(w http.ResponseWriter, call Call) {
	resp := baseResponse(resultUnknown, callToJSON(call), knowledgeAllUnknown(), availabilityUnknown)
	WriteJSON(w, http.StatusOK, resp)
}

// writeConflict reports a same-identity content conflict (409) without touching
// the stored row. The conflict is only reachable after reading the committed row
// for this identity, so p1 knowledge is committed; the other three axes stay
// unknown, and no receipt is disclosed for the conflicting binding.
func (h *Handler) writeConflict(w http.ResponseWriter, call Call) {
	resp := baseResponse(resultError, callToJSON(call),
		knowledgeJSON{P1: knowledgeCommitted, Dispatch: knowledgeUnknown, Content: knowledgeUnknown, Cost: knowledgeUnknown},
		availabilityUnknown)
	resp.Error = &errorJSON{Code: codeBindingConflict, Message: codeBindingConflict}
	WriteJSON(w, http.StatusConflict, resp)
}

// writeIndeterminate reports that a new admission's commit outcome is unknown.
func (h *Handler) writeIndeterminate(w http.ResponseWriter, call Call, err error) {
	var ind *Indeterminate
	_ = errors.As(err, &ind)
	msg := codeRecordingUnavailable
	if ind != nil {
		msg = fmt.Sprintf("admission commit outcome unknown (phase %s)", ind.Phase)
	}
	resp := baseResponse(resultError, callToJSON(call), knowledgeAllUnknown(), availabilityUnknown)
	resp.Error = &errorJSON{Code: codeRecordingUnavailable, Message: msg}
	WriteJSON(w, http.StatusServiceUnavailable, resp)
}

// writeRecordingReject writes a persistence failure with the given p1 knowledge.
func (h *Handler) writeRecordingReject(w http.ResponseWriter, call Call, p1 string) {
	resp := baseResponse(resultError, callToJSON(call),
		knowledgeJSON{P1: p1, Dispatch: knowledgeUnknown, Content: knowledgeUnknown, Cost: knowledgeUnknown},
		availabilityUnknown)
	resp.Error = &errorJSON{Code: codeRecordingUnavailable, Message: codeRecordingUnavailable}
	WriteJSON(w, http.StatusServiceUnavailable, resp)
}

func baseResponse(result string, call *callJSON, k knowledgeJSON, availability string) responseJSON {
	return responseJSON{
		Version:      1,
		Call:         call,
		Result:       result,
		Knowledge:    k,
		Availability: availability,
		// Receipt, Ack, and Error default to nil and serialize as null.
	}
}

// envelopeStatus maps a wire rejection produced before reaching the service to
// its HTTP status. A binding conflict is decided by the service, so it is not
// in this set.
func envelopeStatus(err error) int {
	switch envelopeCode(err) {
	case codeUnsupportedContract, codeUnsupportedProtocol:
		return http.StatusUnprocessableEntity
	default:
		return http.StatusBadRequest
	}
}
