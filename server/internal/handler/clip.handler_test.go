package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/JustinBeaudry/kb/server/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type clipHandlerFixture struct {
	got       domain.StageClip
	completed domain.CompleteClip
}

func (f *clipHandlerFixture) Stage(_ context.Context, _ domain.Principal, in domain.StageClip) (domain.Clip, bool, error) {
	f.got = in
	return domain.Clip{ID: "clip_1", TaskID: "clip-clip_1", ArtifactID: "artifact", Status: domain.ClipPending}, false, nil
}
func (*clipHandlerFixture) List(context.Context, domain.Principal, domain.ClipList) ([]domain.Clip, string, error) {
	return []domain.Clip{}, "", nil
}
func (*clipHandlerFixture) Read(context.Context, domain.Principal, string, string, bool) (domain.Clip, []byte, error) {
	return domain.Clip{}, nil, domain.ErrIncomplete
}
func (f *clipHandlerFixture) Complete(_ context.Context, _ domain.Principal, input domain.CompleteClip) (domain.Clip, error) {
	f.completed = input
	return domain.Clip{ID: input.ID, TaskID: "clip-clip_1", ProjectID: "demo", ArtifactID: "artifact", Status: domain.ClipIngested, Revision: "next", Candidates: []domain.ClipCandidate{{ClaimID: "claim", Revision: "candidate-rev"}}}, nil
}

func TestClipStageHTTPDecodesBoundedBase64(t *testing.T) {
	f := &clipHandlerFixture{}
	e, err := NewServer(captureIdentity{}, nil, nil, nil, nil, nil, nil, nil, slog.New(slog.NewJSONHandler(io.Discard, nil)), WithClips(f))
	require.NoError(t, err)
	raw := []byte(`{"policy_revision":"v1","source_url":"https://example.org/","title":"Page","digest":"8f434346648f6b96df89dda901c5176b10a6d83961dd3c1ac88b59b2dc327aa4","markdown_b64":"aGk="}`)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/clips", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer fixture")
	e.ServeHTTP(rec, req)
	require.Equal(t, 201, rec.Code, rec.Body.String())
	assert.Equal(t, "hi", string(f.got.Markdown))
}

func TestClipCompletionHTTPEscapedRoute(t *testing.T) {
	f := &clipHandlerFixture{}
	e, err := NewServer(captureIdentity{}, nil, nil, nil, nil, nil, nil, nil, slog.New(slog.NewJSONHandler(io.Discard, nil)), WithClips(f))
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/v1/clips/clip_1:complete", bytes.NewBufferString(`{"expected_revision":"head","outcome":"ingested","drafts":[{"text":"a claim","kind":"finding"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer fixture")
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	assert.Equal(t, domain.CompleteClip{ID: "clip_1", ExpectedRevision: "head", Outcome: "ingested", Drafts: []domain.ClipDraft{{Text: "a claim", Kind: "finding"}}}, f.completed)
	assert.JSONEq(t, `[{"claim_id":"claim","revision":"candidate-rev"}]`, candidatesJSON(t, rec.Body.Bytes()))
}

func candidatesJSON(t *testing.T, body []byte) string {
	t.Helper()
	var response struct {
		Candidates json.RawMessage `json:"candidates"`
	}
	require.NoError(t, json.Unmarshal(body, &response))
	return string(response.Candidates)
}

func TestClipHTTPBodyLimits(t *testing.T) {
	for _, tc := range []struct {
		path  string
		limit int
	}{
		{"/v1/clips", domain.MaxClipStageWireBytes},
		{"/v1/clips/clip_1:complete", domain.MaxClipCompleteWireBytes},
	} {
		t.Run(tc.path, func(t *testing.T) {
			f := &clipHandlerFixture{}
			e, err := NewServer(captureIdentity{}, nil, nil, nil, nil, nil, nil, nil, slog.New(slog.NewJSONHandler(io.Discard, nil)), WithClips(f))
			require.NoError(t, err)
			for _, size := range []int{tc.limit, tc.limit + 1} {
				req := httptest.NewRequest(http.MethodPost, tc.path, bytes.NewReader(bytes.Repeat([]byte(" "), size)))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", "Bearer fixture")
				rec := httptest.NewRecorder()
				e.ServeHTTP(rec, req)
				if size == tc.limit {
					assert.Equal(t, 400, rec.Code, rec.Body.String())
				} else {
					assert.Equal(t, 413, rec.Code, rec.Body.String())
				}
			}
		})
	}
}

func TestClipMCPPassagesFitFrameAndPreserveUTF8(t *testing.T) {
	const budget = 512
	content := []byte(strings.Repeat("shell 🌊 <line>\n", 257))
	recovered := make([]byte, 0, len(content))
	next := 0
	for next < len(content) {
		encoded := clipPassageFrame(json.RawMessage("1"), budget, ClipMetadata{ClipId: "clip_1"}, content, next, len(content))
		require.LessOrEqual(t, len(encoded)+1, budget)
		var frame struct {
			Result toolResult `json:"result"`
		}
		require.NoError(t, json.Unmarshal(encoded, &frame))
		require.False(t, frame.Result.IsError)
		require.Len(t, frame.Result.Content, 1)
		var page struct {
			Passage struct {
				Start int    `json:"start_byte"`
				End   int    `json:"end_byte"`
				Text  string `json:"text"`
				More  bool   `json:"more"`
			} `json:"passage"`
		}
		require.NoError(t, json.Unmarshal([]byte(frame.Result.Content[0].Text), &page))
		p := page.Passage
		assert.Equal(t, next, p.Start)
		require.Greater(t, p.End, p.Start)
		assert.Equal(t, p.End < len(content), p.More)
		assert.True(t, utf8.ValidString(p.Text))
		recovered = append(recovered, p.Text...)
		next = p.End
	}
	assert.Equal(t, content, recovered)
}
