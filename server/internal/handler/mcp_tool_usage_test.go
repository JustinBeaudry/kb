package handler

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/JustinBeaudry/kb/server/internal/domain"
	"github.com/JustinBeaudry/kb/server/internal/service"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// auditedRetrieval records its authorization decision the way the real
// retrieval service does.
type auditedRetrieval struct{ *remoteMCPServices }

func (s auditedRetrieval) Retrieve(ctx context.Context, p domain.Principal, r domain.RetrievalRequest) (domain.RetrievalResult, error) {
	err := service.Authorize(p, "retrieval:read", []string{r.Scope.ProjectID})
	domain.ObserveAccess(ctx, p, "retrieval:read", []string{r.Scope.ProjectID}, err == nil)
	if err != nil {
		return domain.RetrievalResult{}, err
	}
	return s.remoteMCPServices.Retrieve(ctx, p, r)
}

func toolRows(seen [][]domain.AccessObservation) [][]domain.AccessObservation {
	out := make([][]domain.AccessObservation, 0, len(seen))
	for _, request := range seen {
		var rows []domain.AccessObservation
		for _, o := range request {
			if strings.HasPrefix(o.Capability, MCPToolCapabilityPrefix) {
				rows = append(rows, o)
			}
		}
		out = append(out, rows)
	}
	return out
}

func TestRemoteMCPCountsEachToolCallInTheAuditTrail(t *testing.T) {
	rec := &accessRecorderFake{}
	services := &remoteMCPServices{}
	e := mustRemoteMCPServer(t, auditedRetrieval{services}, services, rec)

	mcpPost(e, toolCall("memory_search", `{"project_id":"demo","query":"deploy"}`), nil)
	mcpPost(e, toolCall("memory_orient", `{"project_id":"secret","query":"x"}`), nil)
	mcpPost(e, toolCall("memory_status", `{}`), nil)
	// The fixture refuses evidence:read without recording a decision, as the
	// real service does for a missing capability.
	mcpPost(e, toolCall("memory_fetch", `{"artifact_id":"a","locator":"l","mode":"working","project_id":"demo","task_id":"t"}`), nil)
	mcpPost(e, toolCall("memory_search", `{"project_id":"demo","unexpected":1}`), nil)
	mcpPost(e, toolCall("memory_search", `{"project_id":"demo","continuation":"forged"}`), nil)
	mcpPost(e, toolCall("not_a_tool", `{"project_id":"demo"}`), nil)
	mcpPost(e, `[`+toolCall("memory_orient", `{"project_id":"secret"}`)+`,`+strings.Replace(toolCall("memory_search", `{"project_id":"demo"}`), `"id":7`, `"id":8`, 1)+`]`, nil)

	assert.Equal(t, [][]domain.AccessObservation{
		{{ClientID: "agent-a", ProjectID: "demo", Capability: "mcp:memory_search", Allowed: true}},
		// A project outside the grant is never written as given.
		{{ClientID: "agent-a", ProjectID: domain.AccessOutsideGrant, Capability: "mcp:memory_orient", Allowed: false}},
		{{ClientID: "agent-a", Capability: "mcp:memory_status", Allowed: true}},
		{{ClientID: "agent-a", ProjectID: "demo", Capability: "mcp:memory_fetch", Allowed: false}},
		// Invalid arguments: the call did not run.
		{{ClientID: "agent-a", ProjectID: "demo", Capability: "mcp:memory_search", Allowed: false}},
		// A forged continuation is refused before any service runs.
		{{ClientID: "agent-a", ProjectID: "demo", Capability: "mcp:memory_search", Allowed: false}},
		// An unknown name is never written into the trail: that request
		// recorded nothing at all, so it has no entry here.
		// In a batch, one call's refusal does not mark its neighbor refused.
		// Like every row, a tool counts once per request: the same tool
		// twice in one batch is one decision, and denial wins.
		{
			{ClientID: "agent-a", ProjectID: domain.AccessOutsideGrant, Capability: "mcp:memory_orient", Allowed: false},
			{ClientID: "agent-a", ProjectID: "demo", Capability: "mcp:memory_search", Allowed: true},
		},
	}, toolRows(rec.seen))
}

func TestStdioMCPCountsNothing(t *testing.T) {
	b := &mcpBackend{}
	s := NewMCPServer(b, b, b, b)
	c := domain.NewAccessCollector()
	ctx := domain.WithAccessCollector(context.Background(), c)
	_, ok := s.handleOne(ctx, []byte(call(1, "memory_status", `{}`)))
	require.True(t, ok)
	assert.Empty(t, c.Observations())
}

func TestObserveWithinMergesDecisionsAndReportsDenial(t *testing.T) {
	p := domain.Principal{ClientID: "agent", ProjectIDs: []string{"demo"}}
	c := domain.NewAccessCollector()
	ctx := domain.WithAccessCollector(context.Background(), c)
	domain.ObserveAccess(ctx, p, "retrieval:read", []string{"demo"}, false)

	assert.False(t, domain.ObserveWithin(ctx, func(ctx context.Context) {
		domain.ObserveAccess(ctx, p, "retrieval:read", []string{"demo"}, true)
	}), "an earlier denial in the request is not this call's")
	assert.True(t, domain.ObserveWithin(ctx, func(ctx context.Context) {
		domain.ObserveAccess(ctx, p, "status:read", nil, true)
		domain.DenyAccess(ctx)
	}))
	assert.Equal(t, []domain.AccessObservation{
		{ClientID: "agent", Capability: "status:read", Allowed: false},
		{ClientID: "agent", ProjectID: "demo", Capability: "retrieval:read", Allowed: false},
	}, c.Observations(), "denial still wins once merged")

	assert.False(t, domain.ObserveWithin(context.Background(), func(context.Context) {}), "no collector, nothing recorded")
}

func mustRemoteMCPServer(t *testing.T, retrieval RetrievalService, services *remoteMCPServices, rec *accessRecorderFake) http.Handler {
	t.Helper()
	e, err := NewServer(remoteMCPIdentity{}, nil, services, services, retrieval, nil, services, nil, slog.New(slog.NewJSONHandler(io.Discard, nil)), WithRemoteMCP(), WithAccessAudit(rec))
	require.NoError(t, err)
	return e
}
