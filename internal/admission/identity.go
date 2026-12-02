// SPDX-License-Identifier: Apache-2.0

package admission

import (
	"context"
	"errors"
	"net/http"
)

// Identity is the authenticated caller as produced by a trusted verifier.
//
// This slice keeps the authentication seam but records nothing about the
// caller: subject/scope columns, subject comparison, existence trimming and the
// keyed request fingerprint are deferred, so no authorization or ownership
// decision is made here. The identity therefore only answers "is this a trusted
// principal at all", and it is never derived from a client-claimed request
// field.
type Identity struct {
	// Principal names the authenticated subject; the identifier scheme is
	// owned by the authentication source and is opaque to this package.
	Principal string
}

// ErrUnauthenticated reports that no trusted identity is present for the
// request. The handler maps it to a 401 response that discloses no object
// existence.
var ErrUnauthenticated = errors.New("admission: unauthenticated")

// IdentityResolver extracts the authenticated identity for a request. A real
// deployment injects a resolver backed by the authenticated session; it must
// return ErrUnauthenticated when no trusted identity exists. Any other error
// means the identity source could not be consulted (not that the caller is
// anonymous), and the handler reports verification_unavailable rather than
// unauthenticated.
type IdentityResolver func(ctx context.Context, r *http.Request) (Identity, error)

// ContextIdentity is the fail-closed default resolver: it reads an Identity
// placed on the request context by an authenticating middleware and rejects the
// request when none is present. It never reads identity from headers, the URL,
// or the body, so a self-claimed identity cannot reach the admission path.
//
// This repository has no authenticating middleware, and this default is not
// relaxed here: constructing the handler without an explicit resolver rejects
// every request. A verification source is injected only by an explicit entry
// point.
func ContextIdentity(ctx context.Context, _ *http.Request) (Identity, error) {
	id, ok := ctx.Value(identityContextKey{}).(Identity)
	if !ok || id.Principal == "" {
		return Identity{}, ErrUnauthenticated
	}
	return id, nil
}

// WithIdentity returns a context carrying id for a resolver backed by the
// request context. It is the single place a verified identity enters a request;
// the authenticating middleware calls it only after verifying credentials.
func WithIdentity(ctx context.Context, id Identity) context.Context {
	return context.WithValue(ctx, identityContextKey{}, id)
}

type identityContextKey struct{}
