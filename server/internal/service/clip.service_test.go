package service

import (
	"context"
	"testing"
	"time"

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

type clipTestRepo struct{ clip domain.Clip }

func (r *clipTestRepo) Clip(context.Context, Tx, string, string) (domain.Clip, error) {
	if r.clip.ID == "" {
		return domain.Clip{}, domain.ErrIncomplete
	}
	return r.clip, nil
}

func (r *clipTestRepo) SaveClip(_ context.Context, _ Tx, c domain.Clip) error {
	r.clip = c
	return nil
}

func (*clipTestRepo) ListClips(context.Context, Tx, string, string, int64, string, int) ([]domain.Clip, error) {
	return nil, domain.ErrInvalidInput
}

type clipTestAuthority struct{}

func (clipTestAuthority) Snapshot(_ context.Context, _ Tx, p domain.Principal, _ domain.Scope) (domain.RetrievalSnapshot, error) {
	return domain.RetrievalSnapshot{Principal: p}, nil
}

func TestClipRecaptureRecoversMissingStagedUpload(t *testing.T) {
	capture, evidence, objects, collector, _ := captureFixture(t)
	repo := &clipTestRepo{}
	s := NewClipService(directTx{}, repo, evidence, clipTestAuthority{}, capture, objects, nil)
	initial := "---\nclipped_at: 2026-11-29T11:04:05.123Z\n---\n# Test\n"
	recapture := "---\nclipped_at: 2026-11-30T11:04:05.123Z\n---\n# Test\n"
	in := domain.StageClip{SourceURL: "https://example.org", Title: "Test", PolicyRevision: "policy", Markdown: []byte(initial), Digest: TokenDigest(initial)}
	objects.fail = true
	_, _, err := s.Stage(t.Context(), collector, in)
	require.ErrorIs(t, err, domain.ErrUnavailable)
	old := evidence.artifacts[repo.clip.ArtifactID]
	objects.fail = false
	in.Markdown, in.Digest = []byte(recapture), TokenDigest(recapture)
	held := old
	held.UploadLeaseID = "active"
	held.UploadLeaseUntil = time.Now().UTC().Add(CaptureUploadLease)
	evidence.artifacts[old.ID] = held
	_, _, err = s.Stage(t.Context(), collector, in)
	require.ErrorIs(t, err, domain.ErrConflict)
	assert.Equal(t, domain.ArtifactStaged, evidence.artifacts[old.ID].State)

	evidence.artifacts[old.ID] = old
	capture.objects = failedDeleteObjects{ObjectStore: objects}
	_, _, err = s.Stage(t.Context(), collector, in)
	require.ErrorIs(t, err, domain.ErrUnavailable)
	assert.Equal(t, domain.ArtifactAbandoning, evidence.artifacts[old.ID].State)

	capture.objects = objects
	clip, duplicate, err := s.Stage(t.Context(), collector, in)
	require.NoError(t, err)
	assert.False(t, duplicate)
	assert.Equal(t, domain.ArtifactAbandoned, evidence.artifacts[old.ID].State)
	assert.NotEqual(t, old.ID, clip.ArtifactID)
	assert.Equal(t, domain.ClipPending, clip.Status)
	assert.Equal(t, in.Digest, clip.Digest)
	assert.Equal(t, in.Markdown, objects.data[evidence.artifacts[clip.ArtifactID].ObjectKey])
}

func TestClipExactCompletionReplaySurvivesMissingSource(t *testing.T) {
	capture, evidence, objects, collector, _ := captureFixture(t)
	repo := &clipTestRepo{}
	s := NewClipService(directTx{}, repo, evidence, clipTestAuthority{}, capture, objects, nil)
	in := domain.StageClip{SourceURL: "https://example.org", Title: "Test", PolicyRevision: "policy", Markdown: []byte("source"), Digest: TokenDigest("source")}
	clip, _, err := s.Stage(t.Context(), collector, in)
	require.NoError(t, err)
	agent := domain.Principal{ClientID: "agent", Role: domain.RoleAgent, ProjectIDs: []string{"project"}, Capabilities: []string{"evidence:read", "candidate:write"}}
	request := domain.CompleteClip{ID: clip.ID, ExpectedRevision: clip.Revision, Outcome: domain.ClipIngested}
	committed, err := s.Complete(t.Context(), agent, request)
	require.NoError(t, err)
	require.NoError(t, objects.Delete(t.Context(), evidence.artifacts[clip.ArtifactID].ObjectKey))
	replayed, err := s.Complete(t.Context(), agent, request)
	require.NoError(t, err)
	assert.Equal(t, committed, replayed)
	request.Drafts = []domain.ClipDraft{{Kind: "fact", Text: "Other request"}}
	_, err = s.Complete(t.Context(), agent, request)
	assert.ErrorIs(t, err, domain.ErrConflict)
}

func TestClipCompletionRejectsDuplicateTextWithDifferentAssociations(t *testing.T) {
	first := domain.ClipDraft{Kind: "fact", Text: "Same", EntityIDs: []string{"first"}}
	other := domain.ClipDraft{Kind: "fact", Text: "Same", EntityIDs: []string{"second"}}
	request := domain.CompleteClip{ExpectedRevision: "revision", Outcome: domain.ClipIngested, Drafts: []domain.ClipDraft{first, other}}
	assert.ErrorIs(t, validateClipCompletion(request), domain.ErrInvalidInput)
	first.EntityIDs = []string{"first", "second"}
	other.EntityIDs = []string{"second", "first", "second"}
	request.Drafts = []domain.ClipDraft{first, other}
	assert.NoError(t, validateClipCompletion(request))
}
