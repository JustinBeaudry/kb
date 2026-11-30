package domain

import (
	"strings"
	"time"
)

const (
	ClipIDPrefix             = "clip_"
	ClipTaskPrefix           = "clip-" + ClipIDPrefix
	ClipPending              = "pending"
	ClipIngested             = "ingested"
	ClipFailed               = "failed"
	ClipRetry                = "retry"
	MaxClipStageWireBytes    = 12 << 20
	MaxClipCompleteWireBytes = 512 << 10
	MaxClipDraftBytes        = 64 << 10
	MaxClipDrafts            = 16
	MaxClipAttempts          = 3
)

func IsClipTask(id string) bool {
	return strings.HasPrefix(id, ClipTaskPrefix)
}

type Clip struct {
	ID, ProjectID, TaskID, ArtifactID, Status, Revision    string
	Title, SourceURL, IngestionNote, Digest, LastErrorCode string
	Bytes, Attempts                                        int
	CreatedAt                                              time.Time

	// Reservation and exact completion replay are internal persistence state.
	Uploader, PolicyRevision, CompletionFingerprint string
	Candidates                                      []ClipCandidate
}

type StageClip struct {
	ProjectID, SourceURL, Title, IngestionNote, Digest, PolicyRevision string
	Markdown                                                           []byte
}

type ClipList struct {
	ProjectID, Status, After string
	Limit                    int
}

type ClipDraft struct {
	Text      string   `json:"text"`
	Kind      string   `json:"kind"`
	EntityIDs []string `json:"entity_ids,omitempty"`
}

type CompleteClip struct {
	ProjectID, ID, ExpectedRevision, Outcome, FailureCode string
	Drafts                                                []ClipDraft
}

type ClipCandidate struct {
	ClaimID  string `json:"claim_id"`
	Revision string `json:"revision"`
}
