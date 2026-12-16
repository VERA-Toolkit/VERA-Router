// SPDX-License-Identifier: Apache-2.0

package modelchain

import "context"

// ProjectionVersionHeader is the explicit dispatch-time negotiation for the
// Router-to-Agent SSE projection wire shape. Absent or "1" selects the
// original v1 envelope byte-for-byte; "2" opts into the v2 envelope carrying
// reasoning events/fields, usage breakdown, model identity and diagnostics.
const ProjectionVersionHeader = "X-VERA-Projection-Version"

const (
	ProjectionVersionV1 = 1
	ProjectionVersionV2 = 2
)

type projectionVersionContextKey struct{}

// WithProjectionVersion carries the negotiated projection version into
// Service.Begin. Direct callers that do not set it keep the v1 default.
func WithProjectionVersion(ctx context.Context, version int) context.Context {
	return context.WithValue(ctx, projectionVersionContextKey{}, version)
}

func projectionVersionFromContext(ctx context.Context) int {
	if ctx != nil {
		if version, ok := ctx.Value(projectionVersionContextKey{}).(int); ok && version == ProjectionVersionV2 {
			return version
		}
	}
	return ProjectionVersionV1
}

// parseProjectionVersionHeader accepts only the explicit v1/v2 values. An
// absent header is the v1 default.
func parseProjectionVersionHeader(raw string) (int, bool) {
	switch raw {
	case "", "1":
		return ProjectionVersionV1, true
	case "2":
		return ProjectionVersionV2, true
	default:
		return 0, false
	}
}
