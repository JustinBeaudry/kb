package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/JustinBeaudry/kb/server/internal/domain"
	"go.yaml.in/yaml/v3"
)

type ClipRepository interface {
	Clip(context.Context, Tx, string, string) (domain.Clip, error)
	SaveClip(context.Context, Tx, domain.Clip) error
	ListClips(context.Context, Tx, string, string, int64, string, int) ([]domain.Clip, error)
}

type clipEvidence interface {
	Artifact(context.Context, Tx, string) (domain.Artifact, string, error)
}

type clipCapture interface {
	stage(context.Context, string, ArtifactInput, io.Reader, func(context.Context, Tx) error) (domain.Artifact, error)
	policy(context.Context, Tx, domain.Artifact) error
	verifyObject(context.Context, domain.Artifact) error
	retireMissingClip(context.Context, domain.Artifact, func(context.Context, Tx) error) error
	publish(context.Context, Tx, domain.Artifact) (domain.Receipt, error)
}

type clipObjects interface {
	Open(context.Context, string) (io.ReadCloser, error)
}

type clipAuthority interface {
	Snapshot(context.Context, Tx, domain.Principal, domain.Scope) (domain.RetrievalSnapshot, error)
}

type clipCandidateWriter interface {
	writeCandidate(context.Context, Tx, domain.Principal, domain.CandidateInput) (domain.ClaimRevision, error)
}

type ClipService struct {
	tx       Transactor
	repo     ClipRepository
	evidence clipEvidence
	auth     clipAuthority
	capture  clipCapture
	objects  clipObjects
	memory   clipCandidateWriter
}

func NewClipService(tx Transactor, repo ClipRepository, evidence clipEvidence, auth clipAuthority, capture clipCapture, objects clipObjects, memory clipCandidateWriter) *ClipService {
	return &ClipService{tx: tx, repo: repo, evidence: evidence, auth: auth, capture: capture, objects: objects, memory: memory}
}

func (s *ClipService) authorize(ctx context.Context, tx Tx, p domain.Principal, scope domain.Scope, caps ...string) error {
	snapshot, err := s.auth.Snapshot(ctx, tx, p, scope)
	if err != nil {
		return err
	}
	for _, capability := range caps {
		if err = Authorize(p, capability, []string{scope.ProjectID}); err != nil {
			domain.ObserveAccess(ctx, p, capability, []string{scope.ProjectID}, false)
			return err
		}
		if err = authorize(ctx, snapshot.Principal, capability, []string{scope.ProjectID}); err != nil {
			return err
		}
	}
	return nil
}

func clipFingerprint(markdown []byte) string {
	original := TokenDigest(string(markdown))
	if !bytes.HasPrefix(markdown, []byte("---\n")) {
		return original
	}
	rest := markdown[len("---\n"):]
	end := bytes.Index(rest, []byte("\n---\n"))
	if end < 0 || end > 64<<10 {
		return original
	}
	var parsed yaml.Node
	if yaml.Unmarshal(rest[:end], &parsed) != nil || len(parsed.Content) != 1 {
		return original
	}
	root := parsed.Content[0]
	if root.Kind != yaml.MappingNode {
		return original
	}
	keys := make(map[string]bool, len(root.Content)/2)
	line := 0
	var timestamp string
	for i := 0; i < len(root.Content); i += 2 {
		key, value := root.Content[i], root.Content[i+1]
		if key.Kind != yaml.ScalarNode || key.Tag != "!!str" || value.Kind != yaml.ScalarNode || keys[key.Value] {
			return original
		}
		keys[key.Value] = true
		if key.Value != "clipped_at" {
			continue
		}
		if key.Column != 1 || value.Line != key.Line || value.Kind != yaml.ScalarNode || !strings.HasSuffix(value.Value, "Z") {
			return original
		}
		if _, err := time.Parse(time.RFC3339Nano, value.Value); err != nil {
			return original
		}
		line, timestamp = key.Line, value.Value
	}
	if line == 0 {
		return original
	}
	lines := bytes.Split(rest[:end], []byte("\n"))
	raw := string(lines[line-1])
	// Only the single-line forms the extension can generate qualify.
	if raw != "clipped_at: "+timestamp && raw != "clipped_at: '"+timestamp+"'" && raw != "clipped_at: \""+timestamp+"\"" {
		return original
	}
	lines[line-1] = []byte("clipped_at:")
	return captureID(string(bytes.Join(lines, []byte("\n"))), string(rest[end:]))
}

func clipLocator(source string) string {
	const max = 4096
	if len(source) <= max {
		return source
	}
	suffix := "#sha256=" + TokenDigest(source)
	n := max - len(suffix)
	for !utf8.RuneStart(source[n]) {
		n--
	}
	return source[:n] + suffix
}

func clipScope(c domain.Clip) domain.Scope {
	return domain.Scope{ProjectID: c.ProjectID, TaskID: c.TaskID}
}

func (s *ClipService) Stage(ctx context.Context, p domain.Principal, in domain.StageClip) (domain.Clip, bool, error) {
	return s.stageClip(ctx, p, in, true)
}

func (s *ClipService) stageClip(ctx context.Context, p domain.Principal, in domain.StageClip, recoverMissing bool) (domain.Clip, bool, error) {
	project, err := domain.DefaultProject(in.ProjectID, p.ProjectIDs)
	if err != nil {
		return domain.Clip{}, false, err
	}
	if err = authorize(ctx, p, "artifacts:write", []string{project}); err != nil {
		return domain.Clip{}, false, err
	}
	source, err := url.Parse(in.SourceURL)
	if err != nil || source.Hostname() == "" || (source.Scheme != "http" && source.Scheme != "https") || source.User != nil ||
		!utf8.Valid(in.Markdown) || len(in.Markdown) == 0 || int64(len(in.Markdown)) > MaxArtifactBytes || TokenDigest(string(in.Markdown)) != in.Digest ||
		len(in.SourceURL) > 8192 || len(in.Title) > 1024 || len(in.IngestionNote) > 16384 || domain.ValidateIDs(in.Title, in.PolicyRevision) != nil {
		return domain.Clip{}, false, domain.ErrInvalidInput
	}
	source.Host = strings.ToLower(source.Host)
	normalized := source.String()
	if len(normalized) > 8192 {
		return domain.Clip{}, false, domain.ErrInvalidInput
	}
	id := domain.ClipIDPrefix + captureID(project, normalized, clipFingerprint(in.Markdown), in.IngestionNote)
	fresh := domain.Clip{ID: id, ProjectID: project, TaskID: "clip-" + id, Digest: in.Digest, Bytes: len(in.Markdown), Title: in.Title, SourceURL: normalized, IngestionNote: in.IngestionNote, CreatedAt: time.Now().UTC(), Uploader: p.ClientID, PolicyRevision: in.PolicyRevision}
	artifactInput := ArtifactInput{Scope: clipScope(fresh), Digest: in.Digest, Bytes: int64(fresh.Bytes), PolicyRevision: in.PolicyRevision, SourceLocator: clipLocator(normalized), SourcePath: "clips/" + id + ".md"}
	fresh.ArtifactID = artifactIdentity(p.ClientID, artifactInput)
	var reserved domain.Clip
	var resumingRetirement bool
	err = s.tx.Within(ctx, func(ctx context.Context, tx Tx) error {
		if err := s.authorize(ctx, tx, p, clipScope(fresh), "artifacts:write"); err != nil {
			return err
		}
		if err := s.capture.policy(ctx, tx, domain.Artifact{Scope: artifactInput.Scope, Bytes: artifactInput.Bytes, PolicyRevision: artifactInput.PolicyRevision, SourcePath: artifactInput.SourcePath, SourceLocator: artifactInput.SourceLocator}); err != nil {
			return err
		}
		c, err := s.repo.Clip(ctx, tx, project, id)
		if err != nil && !errors.Is(err, domain.ErrIncomplete) {
			return err
		}
		if err == nil {
			a, _, artifactErr := s.evidence.Artifact(ctx, tx, c.ArtifactID)
			if artifactErr != nil && !errors.Is(artifactErr, domain.ErrIncomplete) {
				return artifactErr
			}
			if c.Status != "" {
				if artifactErr != nil {
					return artifactErr
				}
				if err = s.capture.policy(ctx, tx, a); err != nil {
					return err
				}
				if a.State != domain.ArtifactReady || !a.ObjectAvailable {
					return domain.ErrIncomplete
				}
				reserved = c
				return nil
			}
			if a.State == domain.ArtifactReady || a.State == domain.ArtifactAbandoning || (a.State == domain.ArtifactStaged && c.PolicyRevision == in.PolicyRevision) {
				reserved = c
				resumingRetirement = a.State == domain.ArtifactAbandoning
				return nil
			}
		}
		reserved = fresh
		return s.repo.SaveClip(ctx, tx, fresh)
	})
	if err != nil || reserved.Status != "" {
		return reserved, err == nil, err
	}

	check := func(ctx context.Context, tx Tx) error {
		if err := s.authorize(ctx, tx, p, clipScope(reserved), "artifacts:write"); err != nil {
			return err
		}
		current, err := s.repo.Clip(ctx, tx, project, id)
		if err != nil {
			return err
		}
		if current.ArtifactID != reserved.ArtifactID {
			return domain.ErrConflict
		}
		return nil
	}
	var a domain.Artifact
	if !resumingRetirement && reserved.Digest == in.Digest && reserved.PolicyRevision == in.PolicyRevision {
		artifactInput.Bytes = int64(reserved.Bytes)
		a, err = s.capture.stage(ctx, reserved.Uploader, artifactInput, bytes.NewReader(in.Markdown), check)
	} else {
		// A recapture may have a new generated timestamp. Publish the first
		// reserved generation only after proving that its bytes arrived.
		err = s.tx.Within(ctx, func(ctx context.Context, tx Tx) error {
			if err := check(ctx, tx); err != nil {
				return err
			}
			var err error
			a, _, err = s.evidence.Artifact(ctx, tx, reserved.ArtifactID)
			return err
		})
	}
	if err != nil {
		return domain.Clip{}, false, err
	}
	if a.State != domain.ArtifactAbandoning {
		err = s.capture.verifyObject(ctx, a)
		if err != nil && (!recoverMissing || reserved.ArtifactID == fresh.ArtifactID || !errors.Is(err, domain.ErrIncomplete)) {
			return domain.Clip{}, false, err
		}
	}
	if err != nil || a.State == domain.ArtifactAbandoning {
		if !recoverMissing {
			return domain.Clip{}, false, domain.ErrIncomplete
		}
		if err = s.capture.retireMissingClip(ctx, a, check); err != nil {
			return domain.Clip{}, false, err
		}
		return s.stageClip(ctx, p, in, false)
	}
	duplicate := false
	err = s.tx.Within(ctx, func(ctx context.Context, tx Tx) error {
		if err := check(ctx, tx); err != nil {
			return err
		}
		current, err := s.repo.Clip(ctx, tx, project, id)
		if err != nil {
			return err
		}
		if _, err = s.capture.publish(ctx, tx, a); err != nil {
			return err
		}
		duplicate = current.Status != "" || reserved.ArtifactID != fresh.ArtifactID
		if current.Status == "" {
			current.Status = domain.ClipPending
			current.Revision = newRevision()
			if err = s.repo.SaveClip(ctx, tx, current); err != nil {
				return err
			}
		}
		reserved = current
		return nil
	})
	return reserved, duplicate, err
}

func (s *ClipService) get(ctx context.Context, tx Tx, p domain.Principal, project, id string) (domain.Clip, domain.Artifact, error) {
	if err := s.authorize(ctx, tx, p, domain.Scope{ProjectID: project}, "evidence:read", "candidate:write"); err != nil {
		return domain.Clip{}, domain.Artifact{}, err
	}
	c, err := s.repo.Clip(ctx, tx, project, id)
	if err != nil {
		return c, domain.Artifact{}, err
	}
	if c.Status == "" {
		return c, domain.Artifact{}, domain.ErrIncomplete
	}
	a, _, err := s.evidence.Artifact(ctx, tx, c.ArtifactID)
	if err != nil {
		return c, a, err
	}
	if a.State == domain.ArtifactDeleted {
		return c, a, domain.ErrDeleted
	}
	if a.State != domain.ArtifactReady {
		return c, a, domain.ErrIncomplete
	}
	if a.Scope != clipScope(c) || a.Digest != c.Digest {
		return c, a, domain.ErrConflict
	}
	return c, a, s.capture.policy(ctx, tx, a)
}

func (s *ClipService) List(ctx context.Context, p domain.Principal, in domain.ClipList) ([]domain.Clip, string, error) {
	project, err := domain.DefaultProject(in.ProjectID, p.ProjectIDs)
	if err != nil {
		return nil, "", err
	}
	if in.Limit == 0 {
		in.Limit = 25
	}
	if in.Limit < 1 || in.Limit > 50 || (in.Status != "" && in.Status != domain.ClipPending && in.Status != domain.ClipFailed && in.Status != domain.ClipIngested) {
		return nil, "", domain.ErrInvalidInput
	}
	var clips []domain.Clip
	var cursor string
	err = s.tx.Within(ctx, func(ctx context.Context, tx Tx) error {
		if err := s.authorize(ctx, tx, p, domain.Scope{ProjectID: project}, "evidence:read", "candidate:write"); err != nil {
			return err
		}
		var at int64
		var after string
		if in.After != "" {
			raw, err := base64.RawURLEncoding.DecodeString(in.After)
			if err != nil || len(raw) > 256 {
				return domain.ErrInvalidInput
			}
			fields := strings.SplitN(string(raw), ":", 3)
			if len(fields) != 3 || fields[0] != captureID(project, in.Status) || !strings.HasPrefix(fields[2], domain.ClipIDPrefix) {
				return domain.ErrInvalidInput
			}
			at, err = strconv.ParseInt(fields[1], 10, 64)
			if err != nil || at <= 0 {
				return domain.ErrInvalidInput
			}
			after = fields[2]
		}
		rows, err := s.repo.ListClips(ctx, tx, project, in.Status, at, after, in.Limit+1)
		if err != nil {
			return err
		}
		clips = []domain.Clip{}
		for _, c := range rows[:min(len(rows), in.Limit)] {
			a, _, err := s.evidence.Artifact(ctx, tx, c.ArtifactID)
			if err != nil {
				return err
			}
			if err = s.capture.policy(ctx, tx, a); err != nil {
				return err
			}
			clips = append(clips, c)
		}
		if len(rows) > in.Limit {
			last := rows[in.Limit-1]
			cursor = base64.RawURLEncoding.EncodeToString([]byte(captureID(project, in.Status) + ":" + strconv.FormatInt(last.CreatedAt.UnixNano(), 10) + ":" + last.ID))
		}
		return nil
	})
	return clips, cursor, err
}

func (s *ClipService) Read(ctx context.Context, p domain.Principal, project, id string, metadataOnly bool) (domain.Clip, []byte, error) {
	project, err := domain.DefaultProject(project, p.ProjectIDs)
	if err != nil {
		return domain.Clip{}, nil, err
	}
	if domain.ValidateIDs(id) != nil || len(id) > 128 {
		return domain.Clip{}, nil, domain.ErrInvalidInput
	}
	var c domain.Clip
	var a domain.Artifact
	err = s.tx.Within(ctx, func(ctx context.Context, tx Tx) error {
		var err error
		c, a, err = s.get(ctx, tx, p, project, id)
		return err
	})
	if err != nil || metadataOnly {
		return c, nil, err
	}
	if !a.ObjectAvailable {
		return domain.Clip{}, nil, domain.ErrIncomplete
	}
	content, err := s.readClipContent(ctx, c, a)
	if err != nil {
		return c, nil, err
	}
	err = s.tx.Within(ctx, func(ctx context.Context, tx Tx) error {
		current, source, err := s.get(ctx, tx, p, project, id)
		if err != nil {
			return err
		}
		if !source.ObjectAvailable {
			return domain.ErrIncomplete
		}
		if source.ObjectKey != a.ObjectKey || source.Generation != a.Generation {
			return domain.ErrStale
		}
		c = current
		return nil
	})
	if err != nil {
		return domain.Clip{}, nil, err
	}
	return c, content, nil
}

func (s *ClipService) readClipContent(ctx context.Context, c domain.Clip, a domain.Artifact) ([]byte, error) {
	if !a.ObjectAvailable {
		return nil, domain.ErrIncomplete
	}
	r, err := s.objects.Open(ctx, a.ObjectKey)
	if err != nil {
		return nil, err
	}
	content, err := io.ReadAll(io.LimitReader(r, MaxArtifactBytes+1))
	closeErr := r.Close()
	if err != nil || closeErr != nil {
		return nil, domain.ErrUnavailable
	}
	if len(content) != c.Bytes || !utf8.Valid(content) || TokenDigest(string(content)) != c.Digest {
		return nil, domain.ErrIncomplete
	}
	return content, nil
}

func validateClipCompletion(in domain.CompleteClip) error {
	if domain.ValidateIDs(in.ExpectedRevision) != nil || len(in.ExpectedRevision) > domain.MaxRevisionBytes || len(in.Drafts) > domain.MaxClipDrafts {
		return domain.ErrInvalidInput
	}
	switch in.Outcome {
	case domain.ClipIngested:
		if in.FailureCode != "" {
			return domain.ErrInvalidInput
		}
	case domain.ClipFailed:
		if len(in.Drafts) > 0 || !slices.Contains([]string{"content_limit", "invalid_output", "source_unavailable", "timeout"}, in.FailureCode) {
			return domain.ErrInvalidInput
		}
	case domain.ClipRetry:
		if len(in.Drafts) > 0 || in.FailureCode != "" {
			return domain.ErrInvalidInput
		}
	default:
		return domain.ErrInvalidInput
	}
	total := 0
	type draftIdentity struct{ kind, text string }
	associations := make(map[draftIdentity][]string)
	for _, draft := range in.Drafts {
		total += len(draft.Text)
		if total > domain.MaxClipDraftBytes || domain.ValidateIDs(draft.Text, draft.Kind) != nil || len(draft.Kind) > 256 || len(draft.EntityIDs) > 50 {
			return domain.ErrInvalidInput
		}
		for _, id := range draft.EntityIDs {
			if domain.ValidateIDs(id) != nil || len(id) > 256 {
				return domain.ErrInvalidInput
			}
		}
		key := draftIdentity{kind: draft.Kind, text: draft.Text}
		ids := slices.Clone(draft.EntityIDs)
		slices.Sort(ids)
		ids = slices.Compact(ids)
		if previous, duplicate := associations[key]; duplicate && !slices.Equal(previous, ids) {
			return domain.ErrInvalidInput
		}
		associations[key] = ids
	}
	return nil
}

func (s *ClipService) Complete(ctx context.Context, p domain.Principal, in domain.CompleteClip) (domain.Clip, error) {
	if domain.ValidateIDs(in.ID) != nil || len(in.ID) > 128 {
		return domain.Clip{}, domain.ErrInvalidInput
	}
	if err := validateClipCompletion(in); err != nil {
		return domain.Clip{}, err
	}
	project, err := domain.DefaultProject(in.ProjectID, p.ProjectIDs)
	if err != nil {
		return domain.Clip{}, err
	}
	fingerprint := captureID(p.ClientID, in.ID, in.ExpectedRevision, in.Outcome, in.FailureCode, nonEmptyClipDrafts(in.Drafts))
	var c domain.Clip
	var source domain.Artifact
	validTransition := func(c domain.Clip) bool {
		return c.Revision == in.ExpectedRevision && c.Status != domain.ClipIngested && (in.Outcome == domain.ClipRetry) == (c.Status == domain.ClipFailed)
	}
	err = s.tx.Within(ctx, func(ctx context.Context, tx Tx) error {
		var err error
		c, source, err = s.get(ctx, tx, p, project, in.ID)
		if err != nil {
			return err
		}
		if c.CompletionFingerprint != fingerprint && !validTransition(c) {
			return domain.ErrConflict
		}
		return nil
	})
	if err != nil {
		return domain.Clip{}, err
	}
	if c.CompletionFingerprint == fingerprint {
		return c, nil
	}
	if in.Outcome == domain.ClipIngested {
		if _, err = s.readClipContent(ctx, c, source); err != nil {
			return domain.Clip{}, err
		}
	}
	err = s.tx.Within(ctx, func(ctx context.Context, tx Tx) error {
		var a domain.Artifact
		var err error
		c, a, err = s.get(ctx, tx, p, project, in.ID)
		if err != nil {
			return err
		}
		if c.CompletionFingerprint == fingerprint {
			return nil
		}
		if !validTransition(c) {
			return domain.ErrConflict
		}
		if in.Outcome == domain.ClipIngested {
			if !a.ObjectAvailable {
				return domain.ErrIncomplete
			}
			if a.ObjectKey != source.ObjectKey || a.Generation != source.Generation {
				return domain.ErrStale
			}
		}
		switch in.Outcome {
		case domain.ClipIngested:
			c.Candidates = make([]domain.ClipCandidate, 0, len(in.Drafts))
			for _, draft := range in.Drafts {
				id := "clipclaim-" + captureID(c.ID, draft.Kind, draft.Text)
				if slices.ContainsFunc(c.Candidates, func(candidate domain.ClipCandidate) bool { return candidate.ClaimID == id }) {
					continue
				}
				candidate, err := s.memory.writeCandidate(ctx, tx, p, domain.CandidateInput{ClaimID: id, Text: draft.Text, Kind: draft.Kind, EntityIDs: draft.EntityIDs, Scope: a.Scope, Evidence: []domain.EvidenceRef{{ArtifactID: a.ID, Digest: a.Digest, Locator: a.SourceLocator, SourceRevision: a.Generation}}})
				if err != nil {
					return err
				}
				c.Candidates = append(c.Candidates, domain.ClipCandidate{ClaimID: id, Revision: candidate.Revision})
			}
			c.Status, c.LastErrorCode = domain.ClipIngested, ""
		case domain.ClipFailed:
			c.Attempts++
			c.LastErrorCode = in.FailureCode
			if c.Attempts >= domain.MaxClipAttempts {
				c.Status = domain.ClipFailed
			}
		case domain.ClipRetry:
			c.Status, c.Attempts, c.LastErrorCode = domain.ClipPending, 0, ""
		}
		c.Revision = newRevision()
		c.CompletionFingerprint = fingerprint
		return s.repo.SaveClip(ctx, tx, c)
	})
	return c, err
}

func nonEmptyClipDrafts(drafts []domain.ClipDraft) []domain.ClipDraft {
	if len(drafts) == 0 {
		return nil
	}
	return drafts
}
