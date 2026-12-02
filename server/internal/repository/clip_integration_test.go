package repository_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/JustinBeaudry/kb/server/internal/domain"
	"github.com/JustinBeaudry/kb/server/internal/gateway"
	"github.com/JustinBeaudry/kb/server/internal/repository"
	"github.com/JustinBeaudry/kb/server/internal/service"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClipInboxRealGraphAndS3(t *testing.T) {
	ctx := t.Context()
	store, jobs, _ := jobsGraph(t)
	objects := captureS3(t)
	owners := repository.NewIdentityRepository(store)
	identity := service.NewIdentityService(store, owners, gateway.NostrIdentity{})
	collector, err := identity.Setup(ctx, domain.OwnerIdentity{ID: "owner", PublicKey: "79be667ef9dcbbac55a06295ce870b07029bfcdb2dce28d959f2815b16f81798"}, service.EnrollInput{ClientID: "collector", Role: domain.RoleCollector, ProjectIDs: []string{"demo"}, Capabilities: []string{"artifacts:write"}})
	require.NoError(t, err)
	owner := domain.Principal{OwnerID: "owner", Role: domain.RoleOwner}
	extra, err := identity.Enroll(ctx, owner, service.EnrollInput{ClientID: "second-collector", Role: domain.RoleCollector, ProjectIDs: []string{"demo"}, Capabilities: []string{"artifacts:write"}})
	require.NoError(t, err)
	agent, err := identity.Enroll(ctx, owner, service.EnrollInput{ClientID: "agent", Role: domain.RoleAgent, ProjectIDs: []string{"demo"}, Capabilities: []string{"retrieval:read", "candidate:write", "evidence:read"}})
	require.NoError(t, err)
	second, err := identity.Enroll(ctx, owner, service.EnrollInput{ClientID: "second-agent", Role: domain.RoleAgent, ProjectIDs: []string{"demo"}, Capabilities: []string{"candidate:write", "evidence:read"}})
	require.NoError(t, err)
	seedCapturePolicy(t, store, domain.Policy{Revision: "p1", SpoolLimitBytes: service.MaxArtifactBytes})
	clipsRepo := repository.NewClipRepository(store)
	evidence := repository.NewEvidenceRepository(store)
	auth := repository.NewRetrievalRepository(store)
	memoryRepo := repository.NewMemoryRepository(store)
	capture := service.NewCaptureService(store, evidence, jobs, objects, auth)
	memory := service.NewMemoryService(store, memoryRepo, auth, evidence, capture)
	inbox := service.NewClipService(store, clipsRepo, evidence, auth, capture, objects, memory)

	original := "---\ntitle: docs\nclipped_at: 2026-11-29T11:04:05.123Z\n---\n# Notes 🐚\n"
	input := domain.StageClip{SourceURL: "https://example.org/Article", Title: "docs", Markdown: []byte(original), Digest: service.TokenDigest(original), PolicyRevision: "p1"}
	staged, duplicate, err := inbox.Stage(ctx, collector.Principal, input)
	require.NoError(t, err)
	assert.False(t, duplicate)
	assert.Equal(t, domain.ClipPending, staged.Status)
	assert.NotEmpty(t, staged.ArtifactID)

	recapture := "---\ntitle: docs\nclipped_at: 2026-11-30T11:04:05.123Z\n---\n# Notes 🐚\n"
	input.Markdown, input.Digest = []byte(recapture), service.TokenDigest(recapture)
	dup, duplicate, err := inbox.Stage(ctx, extra.Principal, input)
	require.NoError(t, err)
	assert.True(t, duplicate)
	assert.Equal(t, staged.ArtifactID, dup.ArtifactID)
	assert.Equal(t, staged.ID, dup.ID)

	rows, after, err := inbox.List(ctx, agent.Principal, domain.ClipList{Status: "pending"})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Empty(t, after)
	assert.Equal(t, staged.ID, rows[0].ID)
	_, _, err = inbox.List(ctx, collector.Principal, domain.ClipList{})
	assert.ErrorIs(t, err, domain.ErrForbidden)
	_, _, err = inbox.Read(ctx, agent.Principal, "other", staged.ID, false)
	assert.ErrorIs(t, err, domain.ErrForbidden)
	read, markdown, err := inbox.Read(ctx, agent.Principal, "", staged.ID, false)
	require.NoError(t, err)
	assert.Equal(t, original, string(markdown))
	assert.Equal(t, service.TokenDigest(original), read.Digest)

	in := domain.CompleteClip{ID: staged.ID, ExpectedRevision: staged.Revision, Outcome: "ingested", Drafts: []domain.ClipDraft{{Text: "First fact", Kind: "finding"}, {Text: "Second fact", Kind: "finding"}}}
	_, err = memory.Submit(ctx, agent.Principal, domain.CandidateInput{ClaimID: "foreign", Scope: domain.Scope{ProjectID: "demo", TaskID: staged.TaskID}, Text: "Should be refused", Kind: "finding"})
	assert.ErrorIs(t, err, domain.ErrForbidden)
	// Interrupt the final transaction after candidate and receipt writes.
	rollback := service.NewClipService(&interruptTx{Transactor: store, failIn: 2}, clipsRepo, evidence, auth, capture, objects, memory)
	_, err = rollback.Complete(ctx, agent.Principal, in)
	assert.ErrorIs(t, err, domain.ErrUnavailable)
	postRollback, _, err := inbox.Read(ctx, agent.Principal, "", staged.ID, true)
	require.NoError(t, err)
	assert.Equal(t, domain.ClipPending, postRollback.Status)
	assert.Equal(t, staged.Revision, postRollback.Revision)

	type result struct {
		clip      domain.Clip
		principal domain.Principal
		req       domain.CompleteClip
		err       error
	}
	results := make(chan result, 2)
	go func() { r, e := inbox.Complete(ctx, agent.Principal, in); results <- result{r, agent.Principal, in, e} }()
	competing := in
	competing.Drafts = []domain.ClipDraft{{Text: "Another interpretation", Kind: "finding"}}
	go func() {
		r, e := inbox.Complete(ctx, second.Principal, competing)
		results <- result{r, second.Principal, competing, e}
	}()
	winner, loser := <-results, <-results
	if winner.err != nil {
		winner, loser = loser, winner
	}
	require.NoError(t, winner.err)
	assert.ErrorIs(t, loser.err, domain.ErrConflict)
	assert.Equal(t, domain.ClipIngested, winner.clip.Status)
	assert.Len(t, winner.clip.Candidates, len(winner.req.Drafts))
	replayed, err := inbox.Complete(ctx, winner.principal, winner.req)
	require.NoError(t, err)
	assert.Equal(t, winner.clip.Candidates, replayed.Candidates)
	assert.Equal(t, winner.clip.Revision, replayed.Revision)
	require.NoError(t, store.Within(ctx, func(ctx context.Context, tx domain.Tx) error {
		for _, receipt := range winner.clip.Candidates {
			claim, _, err := memoryRepo.Head(ctx, tx, receipt.ClaimID)
			if err != nil {
				return err
			}
			assert.Equal(t, domain.ClaimCandidate, claim.Status)
			if assert.Len(t, claim.Evidence, 1) {
				assert.Equal(t, domain.TrustSubmitted, claim.Evidence[0].Origin.Trust)
				assert.Equal(t, staged.ArtifactID, claim.Evidence[0].ArtifactID)
			}
		}
		return nil
	}))
	rows, after, err = inbox.List(ctx, agent.Principal, domain.ClipList{Status: "pending"})
	require.NoError(t, err)
	assert.Empty(t, rows)
	assert.Empty(t, after)

	require.NoError(t, store.Within(ctx, func(ctx context.Context, tx domain.Tx) error {
		inventory, err := repository.NewBackupRepository(store).InventoryPage(ctx, tx, "", 100)
		if err != nil {
			return err
		}
		assert.True(t, slices.ContainsFunc(inventory, func(object domain.BackupObject) bool {
			return object.ArtifactID == staged.ArtifactID && object.Digest == read.Digest && object.Available && !object.Deleted
		}))
		return nil
	}))

	source := captureArtifact(t, store, evidence, staged.ArtifactID)
	receipt := winner.clip.Candidates[0]
	excerpt := "Notes 🐚"
	start := strings.Index(original, excerpt)
	host := service.NewHostCaptureService(store, evidence, jobs, objects, owners)
	verify := service.NewVerificationService(store, repository.NewVerificationRepository(store), repository.NewPublicationRepository(store), owners, evidence, host)
	draft := service.AdjudicationDraft{ProjectID: "demo", CandidateRevision: receipt.Revision, ExpectedCandidateHead: receipt.Revision,
		Action: "verify", IdempotencyKey: "verify-clip-candidate", TargetID: "approved-clip-finding", TargetText: "Owner approved note", TargetKind: "finding",
		Excerpts: []service.ExcerptSelection{{ArtifactID: staged.ArtifactID, SourceRevision: source.Generation, SourceDigest: read.Digest,
			Start: int64(start), End: int64(start + len(excerpt)), ExpectedExcerptDigest: service.TokenDigest(excerpt)}},
	}
	prepared, err := verify.PreviewHost(ctx, draft)
	require.NoError(t, err)
	accepted, err := verify.AdjudicateHost(ctx, service.AdjudicationInput{AdjudicationDraft: draft, ExpectedDigest: prepared.Digest})
	require.NoError(t, err)
	assert.NotEmpty(t, accepted.TargetRevision)

	lifecycle := service.NewLifecycleService(store, repository.NewLifecycleRepository(store), repository.NewIdentityRepository(store), jobs, objects, &lifecycleJournal{head: domain.JournalBarrier{Namespace: "clip-fixture"}}, time.Now)
	selection := domain.DeleteSelection{ProjectID: "demo", IDs: []string{staged.ArtifactID}, IdempotencyKey: "delete-clip-source"}
	preview, err := lifecycle.PreviewHost(ctx, selection)
	require.NoError(t, err)
	selection.ExpectedSelectionDigest = preview.SelectionDigest
	_, err = lifecycle.DeleteHost(ctx, selection)
	require.NoError(t, err)
	_, _, err = inbox.Read(ctx, agent.Principal, "", staged.ID, true)
	assert.ErrorIs(t, err, domain.ErrDeleted)
	_, _, err = inbox.Stage(ctx, extra.Principal, input)
	assert.ErrorIs(t, err, domain.ErrDeleted)
	rows, _, err = inbox.List(ctx, agent.Principal, domain.ClipList{})
	require.NoError(t, err)
	assert.Empty(t, rows)

	input.SourceURL = "https://example.org/second"
	missing, _, err := inbox.Stage(ctx, collector.Principal, input)
	require.NoError(t, err)
	source = captureArtifact(t, store, evidence, missing.ArtifactID)
	require.NoError(t, objects.Delete(ctx, source.ObjectKey))
	_, _, err = inbox.Read(ctx, agent.Principal, "", missing.ID, false)
	assert.ErrorIs(t, err, domain.ErrIncomplete)
	require.NoError(t, store.Within(ctx, func(ctx context.Context, tx domain.Tx) error {
		return evidence.Availability(ctx, tx, source.ID, source.ObjectKey, false)
	}))
	metadata, _, err := inbox.Read(ctx, agent.Principal, "", missing.ID, true)
	require.NoError(t, err)
	assert.Equal(t, missing.ID, metadata.ID)
	for attempt := 1; attempt <= domain.MaxClipAttempts; attempt++ {
		metadata, err = inbox.Complete(ctx, agent.Principal, domain.CompleteClip{ID: metadata.ID, ExpectedRevision: metadata.Revision, Outcome: domain.ClipFailed, FailureCode: "source_unavailable"})
		require.NoError(t, err)
		assert.Equal(t, attempt, metadata.Attempts)
	}
	assert.Equal(t, domain.ClipFailed, metadata.Status)
	rows, _, err = inbox.List(ctx, agent.Principal, domain.ClipList{Status: domain.ClipFailed})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, missing.ID, rows[0].ID)
}
