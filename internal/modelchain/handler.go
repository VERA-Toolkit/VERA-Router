// SPDX-License-Identifier: Apache-2.0

package modelchain

import (
	"errors"
	"io"
	"net/http"

	"github.com/VERA-Toolkit/VERA-Router/internal/admission"
)

// Handler serves the development-only model-chain operations. It resolves the
// caller identity before parsing any body; the identity gates authentication
// only, exactly like the admission slice, and makes no ownership decision.
type Handler struct {
	svc     *Service
	resolve admission.IdentityResolver
}

// Register adds the managed model-chain routes to mux. resolve is how the
// authenticated identity enters; nil keeps the fail-closed
// admission.ContextIdentity default, which rejects every request.
func Register(mux *http.ServeMux, svc *Service, resolve admission.IdentityResolver) {
	if resolve == nil {
		resolve = admission.ContextIdentity
	}
	h := &Handler{svc: svc, resolve: resolve}
	mux.HandleFunc("POST "+DispatchPath, h.handleDispatch)
	mux.HandleFunc("POST "+StopPath, h.handleStop)
}

func (h *Handler) handleDispatch(w http.ResponseWriter, r *http.Request) {
	if _, err := h.resolve(r.Context(), r); err != nil {
		writeIdentityReject(w, err)
		return
	}
	if !admission.RequireJSONContentType(r) {
		writeRejection(w, http.StatusBadRequest, codeInvalidEnvelope, nil, "content type must be application/json")
		return
	}
	projectionVersion, ok := parseProjectionVersionHeader(r.Header.Get(ProjectionVersionHeader))
	if !ok {
		writeRejection(w, http.StatusUnprocessableEntity, codeUnsupportedContract, nil, "unsupported projection version")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err != nil {
		writeRejection(w, http.StatusBadRequest, codeInvalidEnvelope, nil, "request body could not be read")
		return
	}

	req, err := admission.ParseStartRequest(body)
	if err != nil {
		writeRejection(w, admission.EnvelopeStatus(err), admission.EnvelopeCode(err), nil, admission.EnvelopeCode(err))
		return
	}
	dispatch, err := h.svc.Begin(WithProjectionVersion(r.Context(), projectionVersion), req)
	if err != nil {
		writeDispatchError(w, req.Call, err)
		return
	}

	flusher, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	emit := func(e Event) error {
		frame, err := encodeSSE(e)
		if err != nil {
			return err
		}
		if _, err := w.Write(frame); err != nil {
			return err
		}
		if flusher != nil {
			flusher.Flush()
		}
		return nil
	}
	dispatch.Run(emit)
}

func (h *Handler) handleStop(w http.ResponseWriter, r *http.Request) {
	if _, err := h.resolve(r.Context(), r); err != nil {
		writeIdentityReject(w, err)
		return
	}
	if !admission.RequireJSONContentType(r) {
		writeRejection(w, http.StatusBadRequest, codeInvalidEnvelope, nil, "content type must be application/json")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err != nil {
		writeRejection(w, http.StatusBadRequest, codeInvalidEnvelope, nil, "request body could not be read")
		return
	}
	call, err := decodeStopRequest(body)
	if err != nil {
		writeRejection(w, http.StatusBadRequest, codeInvalidEnvelope, nil, "invalid stop envelope")
		return
	}

	res := h.svc.Stop(r.Context(), call)
	status := http.StatusOK
	if res.Result == StopRequested {
		status = http.StatusAccepted
	}
	callPtr := admission.CallToJSON(call)
	admission.WriteJSON(w, status, responseJSON{
		Version:      1,
		Call:         callPtr,
		Result:       res.Result,
		Knowledge:    res.Knowledge,
		Availability: res.Availability,
	})
}

// writeDispatchError maps a pre-stream dispatch rejection. Every branch here is
// reached before a provider request was sent.
func writeDispatchError(w http.ResponseWriter, call admission.Call, err error) {
	var cfgErr *ConfigError
	switch {
	case errors.As(err, &cfgErr):
		writeRejection(w, http.StatusServiceUnavailable, codeConfigurationAvailable, &call, cfgErr.Error())
	case errors.Is(err, ErrConfiguration):
		writeRejection(w, http.StatusServiceUnavailable, codeConfigurationAvailable, &call, "the fixed local model-chain configuration is unavailable")
	case errors.Is(err, ErrNotAdmitted):
		writeRejection(w, http.StatusConflict, codeNotAdmitted, &call, "the call is not admitted")
	case errors.Is(err, ErrContentConflict):
		writeRejectionWithKnowledge(w, http.StatusConflict, "binding_conflict", &call,
			Knowledge{P1: knowledgeCommitted, Dispatch: knowledgeUnknown, Content: knowledgeUnknown, Cost: knowledgeUnknown},
			"the original request does not match the admitted content")
	case errors.Is(err, ErrStoreUnavailable):
		writeRejection(w, http.StatusServiceUnavailable, codeRecordingUnavailable, &call, "the admission store is unavailable")
	case errors.Is(err, ErrDispatchConflict):
		writeRejectionWithKnowledge(w, http.StatusConflict, codeDispatchConflict, &call,
			Knowledge{P1: knowledgeCommitted, Dispatch: knowledgeUnknown, Content: knowledgeUnknown, Cost: knowledgeUnknown},
			"the call was already dispatched; no second attempt was created")
	case errors.Is(err, ErrInvalidRequest):
		writeRejectionWithKnowledge(w, http.StatusUnprocessableEntity, codeUnsupportedContract, &call,
			Knowledge{P1: knowledgeCommitted, Dispatch: knowledgeNotStarted, Content: knowledgeNotStarted, Cost: knowledgeUnknown},
			providerMessage(err))
	default:
		writeRejection(w, http.StatusInternalServerError, codeInternalError, &call, "internal error")
	}
}

// writeIdentityReject maps a resolver error the way the admission slice does:
// unauthenticated keeps the closed 401 shape, while any other resolver error
// means the identity source could not be consulted and is reported as
// verification_unavailable. The whole classification, including the error
// message, is the shared admission.IdentityReject and is passed through
// unchanged, so both entry points emit the same decision.
func writeIdentityReject(w http.ResponseWriter, err error) {
	res := admission.IdentityReject(err)
	writeRejectionWithKnowledgeAndAvailability(w, res.Status, res.Code, nil, knowledgeAllUnknown(), res.Availability, res.Message)
}

func writeRejection(w http.ResponseWriter, status int, code string, call *admission.Call, message string) {
	writeRejectionWithKnowledge(w, status, code, call, knowledgeAllUnknown(), message)
}

func writeRejectionWithKnowledge(w http.ResponseWriter, status int, code string, call *admission.Call, k Knowledge, message string) {
	writeRejectionWithKnowledgeAndAvailability(w, status, code, call, k, availabilityUnknown, message)
}

func writeRejectionWithKnowledgeAndAvailability(w http.ResponseWriter, status int, code string, call *admission.Call, k Knowledge, availability, message string) {
	var callPtr *admission.CallJSON
	if call != nil {
		callPtr = admission.CallToJSON(*call)
	}
	if message == "" {
		message = code
	}
	admission.WriteJSON(w, status, responseJSON{
		Version:      1,
		Call:         callPtr,
		Result:       "error",
		Knowledge:    k,
		Availability: availability,
		Error:        &admission.ErrorJSON{Code: code, Message: message},
	})
}
