// SPDX-License-Identifier: Apache-2.0

package modelchain

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/VERA-Toolkit/VERA-Router/internal/admission"
	"github.com/VERA-Toolkit/VERA-Router/internal/deepseek"
)

// LookupStore is the read side of the admission store seam. The model chain
// never writes admission facts.
type LookupStore interface {
	Lookup(ctx context.Context, call admission.Call) (*admission.StoredCall, error)
}

// Error identities of the pre-stream dispatch gate. They are all returned
// before any provider request is sent; callers classify with errors.Is.
var (
	ErrNotAdmitted      = errors.New("modelchain: call is not admitted")
	ErrContentConflict  = errors.New("modelchain: content does not match the admitted call")
	ErrStoreUnavailable = errors.New("modelchain: admission store is unavailable")
	ErrDispatchConflict = errors.New("modelchain: call was already dispatched")
	ErrInvalidRequest   = errors.New("modelchain: original request is not dispatchable")
)

const (
	// maxRecordedOutcomes bounds the in-memory terminal-outcome memory used by
	// Stop to answer already-finished. It is deliberately not durable: this
	// slice claims no terminal facts, and after a restart a finished call is
	// honestly reported as unknown again.
	maxRecordedOutcomes = 1024

	protocolOpenAIChat = "openai-chat"
)

type callKey struct {
	namespace  string
	generation string
	callID     string
}

func keyOf(c admission.Call) callKey {
	return callKey{namespace: c.Namespace, generation: c.Generation, callID: c.CallID}
}

type flight struct {
	cancel        context.CancelFunc
	stopRequested atomic.Bool
}

type recordedOutcome struct {
	knowledge    Knowledge
	availability string
}

// Service is the managed model chain. It verifies the committed P1 admission of
// a call, enforces one dispatch per call, gates on the fixed local
// configuration and forwards the original request bytes to the provider.
//
// The service is safe for concurrent use. Its state is process-local: it has no
// durable dispatch/terminal facts, and that limitation is reported instead of
// being papered over.
type Service struct {
	store      LookupStore
	loadConfig func() (Config, error)
	newSender  func(Config) Sender

	mu       sync.Mutex
	flights  map[callKey]*flight
	outcomes map[callKey]recordedOutcome
	order    []callKey
}

// NewService builds the model chain over the admission read seam. A nil store
// fails closed; a nil configuration loader or sender factory makes every
// dispatch reject as unconfigured. Nothing here contacts a provider.
func NewService(store LookupStore, loadConfig func() (Config, error), newSender func(Config) Sender) *Service {
	if loadConfig == nil {
		loadConfig = func() (Config, error) {
			return Config{}, &ConfigError{Missing: []string{EnvAPIKey, EnvModel, EnvPriceInput, EnvPriceOutput}}
		}
	}
	if newSender == nil {
		newSender = func(Config) Sender { return nil }
	}
	return &Service{
		store:      store,
		loadConfig: loadConfig,
		newSender:  newSender,
		flights:    make(map[callKey]*flight),
		outcomes:   make(map[callKey]recordedOutcome),
	}
}

// Begin performs every pre-stream check and claims the single-flight slot for
// the call. On success no provider request has been sent yet; the caller then
// runs Run. On error nothing was sent and no slot is held.
func (s *Service) Begin(ctx context.Context, req admission.StartRequest) (*Dispatch, error) {
	if s == nil || s.store == nil {
		return nil, ErrStoreUnavailable
	}

	row, err := s.store.Lookup(ctx, req.Call)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrStoreUnavailable, err)
	}
	if row == nil {
		return nil, ErrNotAdmitted
	}
	digest := admission.ContentDigest(req)
	if !bytes.Equal(row.ContentSHA256, digest[:]) {
		return nil, ErrContentConflict
	}

	cfg, err := s.loadConfig()
	if err != nil {
		return nil, err
	}
	thinkingEnabled, err := validateOriginalRequest(req, cfg)
	if err != nil {
		return nil, err
	}
	projectionVersion := projectionVersionFromContext(ctx)
	if thinkingEnabled && projectionVersion < ProjectionVersionV2 {
		return nil, fmt.Errorf("%w: thinking enabled requires projection version 2", ErrInvalidRequest)
	}
	if req.Deadline != nil && !req.Deadline.After(time.Now()) {
		return nil, fmt.Errorf("%w: the immutable call deadline has expired", ErrInvalidRequest)
	}
	sender := s.newSender(cfg)
	if sender == nil {
		return nil, fmt.Errorf("%w: provider sender is unavailable", ErrConfiguration)
	}

	k := keyOf(req.Call)
	s.mu.Lock()
	if _, busy := s.flights[k]; busy {
		s.mu.Unlock()
		return nil, fmt.Errorf("%w: a dispatch is in flight", ErrDispatchConflict)
	}
	if _, done := s.outcomes[k]; done {
		s.mu.Unlock()
		return nil, fmt.Errorf("%w: the call already finished", ErrDispatchConflict)
	}
	runCtx, cancel := context.WithCancel(ctx)
	fl := &flight{cancel: cancel}
	s.flights[k] = fl
	s.mu.Unlock()

	return &Dispatch{
		svc:               s,
		key:               k,
		call:              req.Call,
		request:           req.Request,
		deadline:          req.Deadline,
		cfg:               cfg,
		sender:            sender,
		ctx:               runCtx,
		flight:            fl,
		thinkingEnabled:   thinkingEnabled,
		requestedModel:    cfg.Model,
		projectionVersion: projectionVersion,
	}, nil
}

// Dispatch is one claimed dispatch slot. It must be either Run or Abandoned so
// the slot is released and the terminal outcome is recorded.
type Dispatch struct {
	svc      *Service
	key      callKey
	call     admission.Call
	request  []byte
	deadline *time.Time
	cfg      Config
	sender   Sender
	ctx      context.Context
	flight   *flight
	// thinkingEnabled is the trusted mode snapshot from configuration. Only
	// an enabled snapshot may project reasoning into events.
	thinkingEnabled bool
	requestedModel  string
	// projectionVersion is the negotiated Router-to-Agent SSE wire version.
	projectionVersion int

	finishOnce sync.Once
}

// validateOriginalRequest checks that the admitted bytes are a dispatchable
// original request for the fixed local model. The bytes are validated, never
// re-encoded: the Router sends exactly the admitted bytes to the provider.
func validateOriginalRequest(req admission.StartRequest, cfg Config) (bool, error) {
	if req.Protocol != protocolOpenAIChat {
		return false, fmt.Errorf("%w: protocol %q is not implemented", ErrInvalidRequest, req.Protocol)
	}
	decoded, err := deepseek.DecodeRequest(req.Request)
	if err != nil {
		return false, fmt.Errorf("%w: original request is not a valid Chat Completions request: %w", ErrInvalidRequest, err)
	}
	if decoded.Model != cfg.Model {
		return false, fmt.Errorf("%w: request model does not match the configured local model", ErrInvalidRequest)
	}
	if !decoded.Stream {
		return false, fmt.Errorf("%w: request does not enable streaming", ErrInvalidRequest)
	}
	if decoded.StreamOptions == nil || !decoded.StreamOptions.IncludeUsage {
		return false, fmt.Errorf("%w: request does not enable stream usage reporting", ErrInvalidRequest)
	}
	return validateRequestThinking(decoded, cfg)
}

// validateRequestThinking admits explicitly disabled requests or, only when the
// trusted Router configuration allows thinking, enabled requests with a local
// low/high/max effort. Legal effort values come from the trusted caller's
// snapshot in the request bytes: the Router validates them and never selects,
// rewrites or trusts a model-proposed effort.
func validateRequestThinking(decoded *deepseek.Request, cfg Config) (bool, error) {
	if decoded.Thinking == nil {
		return false, fmt.Errorf("%w: request does not explicitly declare a thinking switch", ErrInvalidRequest)
	}
	switch decoded.Thinking.Type {
	case deepseek.ThinkingTypeDisabled:
		if decoded.ReasoningEffort != "" {
			return false, fmt.Errorf("%w: request carries reasoning effort while thinking is disabled", ErrInvalidRequest)
		}
		return false, nil
	case deepseek.ThinkingTypeEnabled:
		if !cfg.AllowThinking {
			return false, fmt.Errorf("%w: thinking is disabled by the trusted Router configuration", ErrInvalidRequest)
		}
		if !deepseek.ValidReasoningEffort(decoded.ReasoningEffort) {
			return false, fmt.Errorf("%w: request reasoning effort is not in the local allowlist", ErrInvalidRequest)
		}
		return true, nil
	default:
		return false, fmt.Errorf("%w: request thinking type is not enabled or disabled", ErrInvalidRequest)
	}
}

// Run sends the original request bytes to the provider and projects the stream.
// Pre-stream failures are reported by Begin; Run reports every later outcome as
// a terminal event, never as success unless the provider stream completed.
func (d *Dispatch) Run(emit func(Event) error) {
	if d == nil {
		return
	}

	var emitErr error
	send := func(e Event) error {
		if emitErr != nil {
			return emitErr
		}
		if emit == nil {
			emitErr = errors.New("modelchain: no event sink")
			return emitErr
		}
		if e.ProjectionVersion == 0 {
			e.ProjectionVersion = d.projectionVersion
		}
		if err := emit(e); err != nil {
			emitErr = err
			return err
		}
		return nil
	}

	started := Knowledge{P1: knowledgeCommitted, Dispatch: knowledgeStarted, Content: knowledgeOpen, Cost: knowledgeUnknown}
	if err := send(Event{Type: EventCallStarted, Call: d.call, Knowledge: started}); err != nil {
		d.finish(recordedOutcome{
			knowledge:    Knowledge{P1: knowledgeCommitted, Dispatch: knowledgeStarted, Content: knowledgeUnknown, Cost: knowledgeUnknown},
			availability: availabilityUnknown,
		})
		return
	}

	ctx := d.ctx
	if d.deadline != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, *d.deadline)
		defer cancel()
	}

	result := d.sender.Stream(ctx, d.request,
		func(delta string) error {
			return send(Event{Type: EventContentDelta, Call: d.call, Delta: delta, Knowledge: started})
		},
		func(delta string) error {
			if delta == "" || !d.thinkingEnabled {
				return nil
			}
			return send(Event{Type: EventReasoningDelta, Call: d.call, Delta: delta, Knowledge: started})
		},
		func(toolCall deepseek.ToolCallDelta) error {
			// Project the provider fragment as-is. Nothing is assembled,
			// parsed or executed here: the consumer aggregates by index and a
			// partial proposal never becomes a completed call at the Router.
			return send(Event{
				Type:              EventToolCallDelta,
				Call:              d.call,
				ToolCallIndex:     toolCall.Index,
				ToolCallID:        toolCall.ID,
				ToolCallName:      toolCall.Name,
				ToolCallArguments: toolCall.Arguments,
				Knowledge:         started,
			})
		})

	if emitErr != nil {
		// The caller is gone or the event sink failed. Record the interruption
		// without pretending a terminal event was delivered.
		d.finish(recordedOutcome{
			knowledge:    Knowledge{P1: knowledgeCommitted, Dispatch: knowledgeStarted, Content: knowledgeInterrupted, Cost: knowledgeUnknown},
			availability: availabilityUnknown,
		})
		return
	}

	terminal, outcome := d.classify(result)
	_ = send(terminal)
	d.finish(outcome)
}

// classify maps a decoded provider result to the terminal event and the
// outcome Stop can later report. Completed wins a Stop race: a stream that
// actually finished is never rewritten as stopped.
func (d *Dispatch) classify(result *deepseek.StreamResult) (Event, recordedOutcome) {
	cur := Knowledge{P1: knowledgeCommitted, Dispatch: knowledgeStarted, Content: knowledgeUnknown, Cost: knowledgeUnknown}

	if result == nil {
		return Event{Type: EventCallFailed, Call: d.call, Knowledge: cur, Code: codeInternalError, Message: "provider returned no result"},
			recordedOutcome{knowledge: cur, availability: availabilityUnknown}
	}
	diags := streamDiagnostics(result)

	if d.flight.stopRequested.Load() && result.Status != deepseek.StreamCompleted {
		cur.Content = knowledgeInterrupted
		return Event{Type: EventCallInterrupted, Call: d.call, Knowledge: cur, Reason: "stop_requested", Diagnostics: diags},
			recordedOutcome{knowledge: cur, availability: availabilityAvailable}
	}

	if result.Status == deepseek.StreamCompleted {
		if len(diags) > 0 {
			return d.unsupportedResponseField(cur, diags)
		}
		return d.classifyCompleted(result)
	}
	terminal, outcome := d.classifyNonCompleted(result, cur)
	terminal.Diagnostics = diags
	return terminal, outcome
}

// streamDiagnostics returns unknown-field metadata from a decoded result.
func streamDiagnostics(result *deepseek.StreamResult) []deepseek.FieldDiagnostic {
	if result == nil {
		return nil
	}
	if result.Response != nil && len(result.Response.Diagnostics) > 0 {
		return result.Response.Diagnostics
	}
	return result.Diagnostics
}

// unsupportedResponseField turns unmodeled non-null provider fields into a
// bounded local failure carrying only path/length/digest metadata. It never
// reports the response as completed and never echoes raw values.
func (d *Dispatch) unsupportedResponseField(cur Knowledge, diags []deepseek.FieldDiagnostic) (Event, recordedOutcome) {
	return Event{
			Type: EventCallFailed, Call: d.call, Knowledge: cur,
			Code: codeUnsupportedResponseField, Message: "provider response contains fields this Router does not model",
			Diagnostics: diags,
		},
		recordedOutcome{knowledge: cur, availability: availabilityAvailable}
}

// classifyCompleted maps a completed provider stream. The two provider
// interruption finish reasons become a deterministic call.interrupted (never a
// completed call and never decode_error); everything else keeps the existing
// completed projection. Already-reported usage and model identity metadata are
// retained on both outcomes rather than discarded; cost is pending only when a
// billable estimate could be derived, otherwise unknown. Partial reasoning is
// never projected on an interrupted terminal.
func (d *Dispatch) classifyCompleted(result *deepseek.StreamResult) (Event, recordedOutcome) {
	finishReason := ""
	usage := (*deepseek.Usage)(nil)
	resp := result.Response
	if resp != nil {
		usage = resp.Usage
		if len(resp.Choices) > 0 {
			finishReason = resp.Choices[0].FinishReason
		}
	}
	interrupted := finishReason == deepseek.FinishReasonAborted || finishReason == deepseek.FinishReasonInsufficientSystemResource
	estimate := estimateUsage(usage, d.cfg)
	content := knowledgeEnded
	if interrupted {
		content = knowledgeInterrupted
	}
	k := Knowledge{P1: knowledgeCommitted, Dispatch: knowledgeStarted, Content: content, Cost: knowledgeUnknown}
	if estimate != nil {
		k.Cost = knowledgePending
	}
	ev := Event{
		Type: EventCallCompleted, Call: d.call, FinishReason: finishReason, Usage: usage,
		Knowledge: k, Estimate: estimate, RequestedModel: d.requestedModel,
	}
	if interrupted {
		ev.Type = EventCallInterrupted
		ev.Reason = finishReason
	}
	if resp != nil {
		ev.ServedModel = resp.Model
		ev.SystemFingerprint = resp.SystemFingerprint
		if !interrupted && d.thinkingEnabled && len(resp.Choices) > 0 {
			if reasoning := resp.Choices[0].Message.ReasoningContent; reasoning != nil {
				value := *reasoning
				ev.ReasoningContent = &value
			}
		}
	}
	return ev, recordedOutcome{knowledge: k, availability: availabilityAvailable}
}

// classifyNonCompleted keeps the existing interrupted/failed classification for
// truncated, incomplete and failed streams. A response-body read failure or a
// pre-header transport failure is a provider transport failure
// (provider_transport_error), never a provider-reported error and never a
// payload decode error. Cancellation and deadline expiry keep their own
// classifications and take precedence; provider status, content type and
// error-envelope failures stay provider_error.
func (d *Dispatch) classifyNonCompleted(result *deepseek.StreamResult, cur Knowledge) (Event, recordedOutcome) {
	switch result.Status {
	case deepseek.StreamTruncated:
		cur.Content = knowledgeInterrupted
		return Event{Type: EventCallInterrupted, Call: d.call, Knowledge: cur, Reason: codeStreamTruncated, Code: codeStreamTruncated, Message: "provider stream ended before [DONE]"},
			recordedOutcome{knowledge: cur, availability: availabilityAvailable}

	case deepseek.StreamIncomplete:
		return Event{Type: EventCallFailed, Call: d.call, Knowledge: cur, Code: codeStreamIncomplete, Message: "provider stream ended without a finish reason"},
			recordedOutcome{knowledge: cur, availability: availabilityAvailable}
	}

	// StreamFailed: classify without turning a transport/decode failure into
	// success, and without echoing any configured secret.
	err := result.Err
	switch {
	case errors.Is(err, context.Canceled):
		cur.Content = knowledgeInterrupted
		return Event{Type: EventCallInterrupted, Call: d.call, Knowledge: cur, Reason: "request_canceled", Code: "canceled", Message: "the call was canceled"},
			recordedOutcome{knowledge: cur, availability: availabilityUnknown}
	case errors.Is(err, context.DeadlineExceeded):
		return Event{Type: EventCallFailed, Call: d.call, Knowledge: cur, Code: codeDeadlineExceeded, Message: "the call deadline expired"},
			recordedOutcome{knowledge: cur, availability: availabilityUnknown}
	case errors.Is(err, deepseek.ErrStreamRead), errors.Is(err, ErrProviderTransport):
		return Event{Type: EventCallFailed, Call: d.call, Knowledge: cur, Code: codeProviderTransportError, Message: providerMessage(err)},
			recordedOutcome{knowledge: cur, availability: availabilityAvailable}
	case errors.Is(err, ErrProviderStatus), errors.Is(err, ErrProviderContentType), errors.Is(err, deepseek.ErrProvider):
		return Event{Type: EventCallFailed, Call: d.call, Knowledge: cur, Code: codeProviderError, Message: providerMessage(err)},
			recordedOutcome{knowledge: cur, availability: availabilityAvailable}
	case errors.Is(err, deepseek.ErrMalformed), errors.Is(err, deepseek.ErrUnsupported), errors.Is(err, deepseek.ErrIncomplete), errors.Is(err, deepseek.ErrTruncated):
		return Event{Type: EventCallFailed, Call: d.call, Knowledge: cur, Code: codeDecodeError, Message: providerMessage(err)},
			recordedOutcome{knowledge: cur, availability: availabilityAvailable}
	default:
		return Event{Type: EventCallFailed, Call: d.call, Knowledge: cur, Code: codeInternalError, Message: providerMessage(err)},
			recordedOutcome{knowledge: cur, availability: availabilityUnknown}
	}
}

// Abandon releases a claimed slot that will not be streamed. It records no
// dispatch attempt and no terminal outcome: nothing was sent, so a later
// dispatch of the same call is still allowed.
func (d *Dispatch) Abandon() {
	if d == nil {
		return
	}
	d.finishOnce.Do(func() {
		d.flight.cancel()
		s := d.svc
		s.mu.Lock()
		delete(s.flights, d.key)
		s.mu.Unlock()
	})
}

func (d *Dispatch) finish(o recordedOutcome) {
	d.finishOnce.Do(func() {
		d.flight.cancel()
		s := d.svc
		s.mu.Lock()
		delete(s.flights, d.key)
		s.recordOutcomeLocked(d.key, o)
		s.mu.Unlock()
	})
}

// Stop requests cancellation of an in-flight upstream dispatch. A call that
// already finished keeps its recorded terminal knowledge; a call this process
// does not know is reported as unknown, never as stopped or not started. Stop
// never claims provider effects were withdrawn or costs settled.
func (s *Service) Stop(ctx context.Context, call admission.Call) StopResult {
	_ = ctx
	if s == nil {
		return StopResult{Result: StopUnknown, Knowledge: knowledgeAllUnknown(), Availability: availabilityUnknown}
	}
	k := keyOf(call)
	s.mu.Lock()
	defer s.mu.Unlock()
	if fl, ok := s.flights[k]; ok {
		fl.stopRequested.Store(true)
		fl.cancel()
		return StopResult{
			Result:       StopRequested,
			Knowledge:    Knowledge{P1: knowledgeCommitted, Dispatch: knowledgeStarted, Content: knowledgeOpen, Cost: knowledgeUnknown},
			Availability: availabilityAvailable,
		}
	}
	if o, ok := s.outcomes[k]; ok {
		return StopResult{Result: StopAlreadyFinished, Knowledge: o.knowledge, Availability: o.availability}
	}
	return StopResult{Result: StopUnknown, Knowledge: knowledgeAllUnknown(), Availability: availabilityUnknown}
}

func (s *Service) recordOutcomeLocked(k callKey, o recordedOutcome) {
	if _, exists := s.outcomes[k]; exists {
		return
	}
	s.outcomes[k] = o
	s.order = append(s.order, k)
	for len(s.order) > maxRecordedOutcomes {
		oldest := s.order[0]
		s.order = s.order[1:]
		delete(s.outcomes, oldest)
	}
}
