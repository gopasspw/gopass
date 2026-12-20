package api

import "context"

// ApplyHostCallbacksForTest exposes applyHostCallbacks to package api_test so
// unit tests can directly verify fail-closed context seams across internal
// crypto and storage packages without exporting test helpers in production builds.
func ApplyHostCallbacksForTest(ctx context.Context, cb HostCallbacks, requireKeyProviders bool) context.Context {
	return applyHostCallbacks(ctx, &cb, requireKeyProviders)
}
