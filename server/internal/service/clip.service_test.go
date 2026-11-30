package service

import (
	"testing"

	"github.com/JustinBeaudry/kb/server/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClipFingerprintIgnoresOnlyGeneratedTimestamp(t *testing.T) {
	before := "---\ntitle: Test\nclipped_at: 2026-11-29T11:04:05.123Z\n---\n# Test\n"
	after := "---\ntitle: Test\nclipped_at: 2026-11-30T11:04:05.123Z\n---\n# Test\n"
	assert.Equal(t, clipFingerprint([]byte(before)), clipFingerprint([]byte(after)))
	assert.NotEqual(t, TokenDigest(before), TokenDigest(after))
	assert.NotEqual(t, clipFingerprint([]byte(after)), clipFingerprint([]byte(after+"edited")))
	ambiguous := "---\nclipped_at: 2026-11-29T11:04:05.123Z\nclipped_at: 2026-11-30T11:04:05.123Z\n---\n"
	assert.Equal(t, TokenDigest(ambiguous), clipFingerprint([]byte(ambiguous)))
}

func TestClipCompletionValidation(t *testing.T) {
	for _, tc := range []struct {
		name    string
		request domain.CompleteClip
		ok      bool
	}{
		{"ingest with empty batch", domain.CompleteClip{ExpectedRevision: "revision", Outcome: "ingested"}, true},
		{"draft for failure rejected", domain.CompleteClip{ExpectedRevision: "revision", Outcome: "failed", FailureCode: "timeout", Drafts: []domain.ClipDraft{{Text: "Fact", Kind: "fact"}}}, false},
		{"unknown failure rejected", domain.CompleteClip{ExpectedRevision: "revision", Outcome: "failed", FailureCode: "raw provider output"}, false},
		{"retry failed entry", domain.CompleteClip{ExpectedRevision: "revision", Outcome: "retry"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateClipCompletion(tc.request)
			if tc.ok {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, domain.ErrInvalidInput)
			}
		})
	}
}
