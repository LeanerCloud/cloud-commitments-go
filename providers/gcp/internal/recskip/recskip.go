// Package recskip records the recommendations a GCP collection dropped so the
// provider can report them as a partial result instead of only logging them.
package recskip

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/logging"
)

// Log collects the recommendations a collection dropped. It is attached to the
// collection context by WithLog and is safe for concurrent use.
type Log struct {
	entries []string
	mu      sync.Mutex
}

type logKey struct{}

// WithLog returns a context carrying a fresh Log and that log.
func WithLog(ctx context.Context) (context.Context, *Log) {
	l := &Log{}
	return context.WithValue(ctx, logKey{}, l), l
}

// Record logs a dropped recommendation and records it in the context's Log, if
// any. scope names where it was dropped (for example "computeengine us-east1").
func Record(ctx context.Context, scope string, err error) {
	logging.Warnf("GCP %s: skipping recommendation: %v", scope, err)
	if l, ok := ctx.Value(logKey{}).(*Log); ok {
		l.mu.Lock()
		l.entries = append(l.entries, fmt.Sprintf("%s: %v", scope, err))
		l.mu.Unlock()
	}
}

// Isolate returns a context with its own Log and a commit func that merges it
// into ctx's Log. A retried call commits only its successful attempt, so skips
// recorded by an abandoned attempt are not counted again.
func Isolate(ctx context.Context) (attemptCtx context.Context, commit func()) {
	parent, ok := ctx.Value(logKey{}).(*Log)
	if !ok {
		return ctx, func() {}
	}
	child, l := WithLog(ctx)
	return child, func() {
		entries := l.Entries()
		parent.mu.Lock()
		parent.entries = append(parent.entries, entries...)
		parent.mu.Unlock()
	}
}

// Entries returns a copy of the recorded skip reasons.
func (l *Log) Entries() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.entries...)
}

// RegionFailure is one region whose collection errored.
type RegionFailure struct {
	Err    error
	Region string
}

// PartialResultError reports that a collection is incomplete: it dropped
// recommendations it could not convert (non-USD currency, malformed amount,
// unrecognized term) and/or some regions failed outright. The recommendations
// that did succeed are returned alongside it.
type PartialResultError struct {
	// Failed lists the regions whose collection errored; their rows are unknown,
	// not empty, so callers must not evict what they stored for them.
	Failed []RegionFailure
	// Skipped holds the dropped recommendations' reasons.
	Skipped []string
}

// Partial marks the error as one that accompanies usable recommendations; the
// cross-provider partial-result check matches on this method.
func (e *PartialResultError) Partial() bool { return true }

// SkippedCount returns the number of skipped recommendations, so callers can
// match an interface instead of parsing the message.
func (e *PartialResultError) SkippedCount() int { return len(e.Skipped) }

// SkipReasons returns a copy of the per-recommendation skip reasons.
func (e *PartialResultError) SkipReasons() []string { return append([]string(nil), e.Skipped...) }

// FailedRegions returns the names of the regions whose collection failed.
func (e *PartialResultError) FailedRegions() []string {
	names := make([]string, 0, len(e.Failed))
	for _, f := range e.Failed {
		names = append(names, f.Region)
	}
	return names
}

// Unwrap exposes every region's error to errors.Is and errors.As.
func (e *PartialResultError) Unwrap() []error {
	errs := make([]error, 0, len(e.Failed))
	for _, f := range e.Failed {
		if f.Err != nil {
			errs = append(errs, f.Err)
		}
	}
	return errs
}

// Error lists the failed region names but not their causes, which can carry
// project identifiers; the causes stay reachable through Unwrap.
func (e *PartialResultError) Error() string {
	var parts []string
	if len(e.Failed) > 0 {
		parts = append(parts, fmt.Sprintf("%d region(s) failed: %s", len(e.Failed), strings.Join(e.FailedRegions(), ", ")))
	}
	if len(e.Skipped) > 0 {
		parts = append(parts, fmt.Sprintf("%d recommendation(s) skipped: %s", len(e.Skipped), strings.Join(e.Skipped, "; ")))
	}
	if len(parts) == 0 {
		return "gcp recommendations: incomplete result"
	}
	return "gcp recommendations: " + strings.Join(parts, "; ")
}
