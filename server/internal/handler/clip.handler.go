package handler

import (
	"context"

	"github.com/JustinBeaudry/kb/server/internal/domain"
)

type ClipService interface {
	Stage(context.Context, domain.Principal, domain.StageClip) (domain.Clip, bool, error)
	List(context.Context, domain.Principal, domain.ClipList) ([]domain.Clip, string, error)
	Read(context.Context, domain.Principal, string, string, bool) (domain.Clip, []byte, error)
	Complete(context.Context, domain.Principal, domain.CompleteClip) (domain.Clip, error)
}

func WithClips(s ClipService) ServerOption {
	return func(h *IdentityHandler) { h.clips = s }
}

func clipMetadata(c domain.Clip) ClipMetadata {
	meta := ClipMetadata{ClipId: c.ID, ProjectId: c.ProjectID, TaskId: c.TaskID, ArtifactId: c.ArtifactID, Status: ClipStatus(c.Status), Revision: c.Revision, Attempts: c.Attempts, Title: c.Title, SourceUrl: c.SourceURL, Digest: c.Digest, Bytes: c.Bytes, CreatedAt: c.CreatedAt}
	if c.IngestionNote != "" {
		meta.IngestionNote = &c.IngestionNote
	}
	if c.LastErrorCode != "" {
		code := ClipFailureCode(c.LastErrorCode)
		meta.LastErrorCode = &code
	}
	return meta
}

func (h *IdentityHandler) StageClip(ctx context.Context, request StageClipRequestObject) (StageClipResponseObject, error) {
	b := request.Body
	if b == nil {
		return nil, domain.ErrInvalidInput
	}
	c, duplicate, err := h.clips.Stage(ctx, principal(ctx), domain.StageClip{ProjectID: stringValue(b.ProjectId), SourceURL: b.SourceUrl, Title: b.Title, IngestionNote: stringValue(b.IngestionNote), Digest: b.Digest, PolicyRevision: b.PolicyRevision, Markdown: b.MarkdownB64})
	if err != nil {
		return nil, err
	}
	return StageClip201JSONResponse{ClipId: c.ID, TaskId: c.TaskID, ArtifactId: c.ArtifactID, Status: ClipStatus(c.Status), Duplicate: duplicate}, nil
}

func (h *IdentityHandler) ListClips(ctx context.Context, request ListClipsRequestObject) (ListClipsResponseObject, error) {
	args := domain.ClipList{ProjectID: stringValue(request.Params.ProjectId), After: stringValue(request.Params.After)}
	if request.Params.Status != nil {
		args.Status = string(*request.Params.Status)
	}
	if request.Params.Limit != nil {
		args.Limit = *request.Params.Limit
	}
	clips, after, err := h.clips.List(ctx, principal(ctx), args)
	if err != nil {
		return nil, err
	}
	return ListClips200JSONResponse(clipListResult(clips, after)), nil
}

func clipListResult(clips []domain.Clip, after string) ClipListResult {
	r := ClipListResult{Clips: make([]ClipMetadata, 0, len(clips))}
	for _, c := range clips {
		r.Clips = append(r.Clips, clipMetadata(c))
	}
	if after != "" {
		r.After = &after
	}
	return r
}

func (h *IdentityHandler) FetchClip(ctx context.Context, request FetchClipRequestObject) (FetchClipResponseObject, error) {
	meta := request.Params.MetadataOnly != nil && *request.Params.MetadataOnly
	c, content, err := h.clips.Read(ctx, principal(ctx), stringValue(request.Params.ProjectId), request.Id, meta)
	if err != nil {
		return nil, err
	}
	r := FetchClip200JSONResponse{Clip: clipMetadata(c)}
	if !meta {
		r.MarkdownB64 = &content
	}
	return r, nil
}

func (h *IdentityHandler) CompleteClip(ctx context.Context, request CompleteClipRequestObject) (CompleteClipResponseObject, error) {
	b := request.Body
	if b == nil {
		return nil, domain.ErrInvalidInput
	}
	args := domain.CompleteClip{ID: request.Id, ProjectID: stringValue(b.ProjectId), ExpectedRevision: b.ExpectedRevision, Outcome: string(b.Outcome)}
	if b.FailureCode != nil {
		args.FailureCode = string(*b.FailureCode)
	}
	if b.Drafts != nil {
		for _, d := range *b.Drafts {
			draft := domain.ClipDraft{Text: d.Text, Kind: d.Kind}
			if d.EntityIds != nil {
				draft.EntityIDs = *d.EntityIds
			}
			args.Drafts = append(args.Drafts, draft)
		}
	}
	c, err := h.clips.Complete(ctx, principal(ctx), args)
	if err != nil {
		return nil, err
	}
	return CompleteClip200JSONResponse(clipCompleteResult(c)), nil
}

func clipCompleteResult(c domain.Clip) ClipCompleteResult {
	r := ClipCompleteResult{Clip: clipMetadata(c), Candidates: make([]ClipCandidateReceipt, 0, len(c.Candidates))}
	for _, candidate := range c.Candidates {
		r.Candidates = append(r.Candidates, ClipCandidateReceipt{ClaimId: candidate.ClaimID, Revision: candidate.Revision})
	}
	return r
}
