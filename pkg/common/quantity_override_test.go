package common //nolint:revive // pkg/common is the module's core domain package (Recommendation, ProviderType, ...), imported by name (common.X) throughout this repo and by consumer-mcp; renaming would break every consumer import

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestQuantityOverridePhrase(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		requested   int
		recommended int
		want        string
	}{
		{
			name:        "standard over-recommended",
			requested:   12,
			recommended: 8,
			want:        "buy 12 instead of 8",
		},
		{
			name:        "zero recommended",
			requested:   3,
			recommended: 0,
			want:        "buy 3 instead of 0",
		},
		{
			name:        "larger counts",
			requested:   150,
			recommended: 25,
			want:        "buy 150 instead of 25",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, QuantityOverridePhrase(tc.requested, tc.recommended))
		})
	}
}

func TestCheckQuantityOverride(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		confirmation string
		requested    int
		recommended  int
		want         bool
	}{
		{
			name:         "exact match",
			confirmation: "buy 12 instead of 8",
			requested:    12,
			recommended:  8,
			want:         true,
		},
		{
			name:         "zero recommended allowed when requested positive",
			confirmation: "buy 3 instead of 0",
			requested:    3,
			recommended:  0,
			want:         true,
		},
		{
			name:         "leading and trailing spaces trimmed",
			confirmation: "   buy 12 instead of 8   ",
			requested:    12,
			recommended:  8,
			want:         true,
		},
		{
			name:         "leading and trailing tabs and newlines trimmed",
			confirmation: "\t\nbuy 12 instead of 8\r\n\t",
			requested:    12,
			recommended:  8,
			want:         true,
		},
		{
			name:         "internal extra space rejected",
			confirmation: "buy  12 instead of 8",
			requested:    12,
			recommended:  8,
			want:         false,
		},
		{
			name:         "internal extra space between words rejected",
			confirmation: "buy 12 instead  of 8",
			requested:    12,
			recommended:  8,
			want:         false,
		},
		{
			name:         "internal tab rejected",
			confirmation: "buy\t12 instead of 8",
			requested:    12,
			recommended:  8,
			want:         false,
		},
		{
			name:         "wrong case initial capital rejected",
			confirmation: "Buy 12 instead of 8",
			requested:    12,
			recommended:  8,
			want:         false,
		},
		{
			name:         "wrong case uppercase rejected",
			confirmation: "BUY 12 INSTEAD OF 8",
			requested:    12,
			recommended:  8,
			want:         false,
		},
		{
			name:         "wrong requested count rejected",
			confirmation: "buy 11 instead of 8",
			requested:    12,
			recommended:  8,
			want:         false,
		},
		{
			name:         "wrong recommended count rejected",
			confirmation: "buy 12 instead of 7",
			requested:    12,
			recommended:  8,
			want:         false,
		},
		{
			name:         "swapped counts rejected",
			confirmation: "buy 8 instead of 12",
			requested:    12,
			recommended:  8,
			want:         false,
		},
		{
			name:         "empty confirmation rejected",
			confirmation: "",
			requested:    12,
			recommended:  8,
			want:         false,
		},
		{
			name:         "whitespace-only confirmation rejected",
			confirmation: "   \t\n",
			requested:    12,
			recommended:  8,
			want:         false,
		},
		{
			name:         "extra trailing text rejected",
			confirmation: "buy 12 instead of 8 please",
			requested:    12,
			recommended:  8,
			want:         false,
		},
		{
			name:         "requested equals recommended rejected",
			confirmation: "buy 8 instead of 8",
			requested:    8,
			recommended:  8,
			want:         false,
		},
		{
			name:         "requested less than recommended rejected",
			confirmation: "buy 5 instead of 8",
			requested:    5,
			recommended:  8,
			want:         false,
		},
		{
			name:         "both zero rejected",
			confirmation: "buy 0 instead of 0",
			requested:    0,
			recommended:  0,
			want:         false,
		},
		{
			name:         "negative requested rejected",
			confirmation: "buy -1 instead of 0",
			requested:    -1,
			recommended:  0,
			want:         false,
		},
		{
			name:         "negative recommended rejected",
			confirmation: "buy 5 instead of -1",
			requested:    5,
			recommended:  -1,
			want:         false,
		},
		{
			name:         "both negative with requested greater than recommended rejected",
			confirmation: "buy -1 instead of -5",
			requested:    -1,
			recommended:  -5,
			want:         false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, CheckQuantityOverride(tc.confirmation, tc.requested, tc.recommended))
		})
	}
}
