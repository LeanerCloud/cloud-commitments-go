package gcp

import "errors"

// PartialResult is implemented by the error GetRecommendations returns
// alongside usable recommendations when the collection was incomplete. A
// non-empty FailedRegions means those regions' recommendations are unknown, so
// consumers must not treat them as gone (for example, must hold eviction).
// Per-region causes are reachable by asserting interface{ Unwrap() []error }.
type PartialResult interface {
	error
	Partial() bool
	// FailedRegions names the regions whose collection errored.
	FailedRegions() []string
	// SkippedCount and SkipReasons describe recommendations dropped as
	// unconvertible.
	SkippedCount() int
	SkipReasons() []string
}

// AsPartialResult returns the PartialResult in err's chain, if any.
func AsPartialResult(err error) (PartialResult, bool) {
	var partial PartialResult
	if errors.As(err, &partial) {
		return partial, true
	}
	return nil, false
}
