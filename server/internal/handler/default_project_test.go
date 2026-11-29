package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/JustinBeaudry/kb/server/internal/domain"
	"github.com/JustinBeaudry/kb/server/internal/service"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// projectsBackend is an MCP backend whose status reports a chosen set of
// authorized projects, or fails.
type projectsBackend struct {
	*mcpBackend
	projects  []string
	statusErr error
}

func (b *projectsBackend) Status(context.Context) (domain.Status, error) {
	b.statuses++
	return domain.Status{ConnectionState: "available", AuthorizedProjectIDs: b.projects}, b.statusErr
}

func (b *projectsBackend) serviceCalls() int {
	return len(b.retrieves) + len(b.fetches) + len(b.submits) + len(b.checkpoints)
}

func exchangeProjects(t *testing.T, b *projectsBackend, requests ...string) []string {
	t.Helper()
	in := strings.NewReader(strings.Join(requests, "\n") + "\n")
	var out strings.Builder
	require.NoError(t, NewMCPServer(b, b, b, b).ServeStdio(t.Context(), in, &out))
	return strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
}

// scopelessCalls name no project; each needs one.
var scopelessCalls = map[string]string{
	"memory_orient":           `{"query":"retry"}`,
	"memory_search":           `{"query":"retry"}`,
	"memory_fetch":            `{"artifact_id":"a","locator":"l","mode":"working","task_id":"task"}`,
	"memory_submit_candidate": `{"task_id":"task","claim_id":"c","text":"finding","kind":"finding"}`,
	"memory_checkpoint":       `{"checkpoint_id":"cp","task_id":"task","objective":"resume"}`,
}

func TestMCPInfersTheCredentialsOnlyProject(t *testing.T) {
	b := &projectsBackend{mcpBackend: &mcpBackend{text: "x", chunks: 1}, projects: []string{"demo"}}
	var requests []string
	for _, tool := range []string{"memory_orient", "memory_search", "memory_fetch", "memory_submit_candidate", "memory_checkpoint"} {
		requests = append(requests, call(len(requests)+1, tool, scopelessCalls[tool]))
	}

	lines := exchangeProjects(t, b, requests...)

	require.Len(t, lines, 5)
	for _, line := range lines {
		reply := decodeReply(t, line)
		require.Nil(t, reply.Error, line)
		assert.False(t, reply.Result.IsError, line)
	}
	require.Len(t, b.retrieves, 2)
	for _, r := range b.retrieves {
		assert.Equal(t, "demo", r.Scope.ProjectID)
	}
	require.Len(t, b.fetches, 1)
	assert.Equal(t, domain.Scope{ProjectID: "demo", TaskID: "task"}, b.fetches[0].Scope)
	require.Len(t, b.submits, 1)
	assert.Equal(t, domain.Scope{ProjectID: "demo", TaskID: "task"}, b.submits[0].Scope)
	require.Len(t, b.checkpoints, 1)
	assert.Equal(t, domain.Scope{ProjectID: "demo", TaskID: "task"}, b.checkpoints[0].Scope)
}

func TestMCPRefusesToInferWithoutExactlyOneProject(t *testing.T) {
	for _, tc := range []struct {
		name      string
		projects  []string
		statusErr error
	}{
		{"several projects", []string{"demo", "other"}, nil},
		{"no projects", nil, nil},
		{"blank project", []string{""}, nil},
		{"status refused", []string{"demo"}, domain.ErrForbidden},
	} {
		for tool, args := range scopelessCalls {
			t.Run(tc.name+"/"+tool, func(t *testing.T) {
				b := &projectsBackend{mcpBackend: &mcpBackend{text: "x", chunks: 1}, projects: tc.projects, statusErr: tc.statusErr}

				lines := exchangeProjects(t, b, call(1, tool, args))

				var reply struct {
					Error *struct {
						Code    int    `json:"code"`
						Message string `json:"message"`
					} `json:"error"`
				}
				require.NoError(t, json.Unmarshal([]byte(lines[0]), &reply))
				require.NotNil(t, reply.Error, lines[0])
				assert.Equal(t, mcpInvalidParams, reply.Error.Code)
				assert.Contains(t, reply.Error.Message, "project_id is required")
				assert.Zero(t, b.serviceCalls(), "no service runs")
			})
		}
	}
}

func TestMCPNamedProjectIsNeverReplaced(t *testing.T) {
	b := &projectsBackend{mcpBackend: &mcpBackend{text: "x", chunks: 1}, projects: []string{"demo"}}

	exchangeProjects(t, b, call(1, "memory_search", `{"project_id":"other"}`))

	require.Len(t, b.retrieves, 1)
	assert.Equal(t, "other", b.retrieves[0].Scope.ProjectID, "the service authorizes the named project")
	assert.Zero(t, b.statuses, "nothing is inferred when a project is named")
}

func TestMCPFetchPublicationNeverInfersAProject(t *testing.T) {
	b := &projectsBackend{mcpBackend: &mcpBackend{text: "x", chunks: 1}, projects: []string{"demo"}}

	lines := exchangeProjects(t, b,
		call(1, "memory_fetch", `{"artifact_id":"a","locator":"l"}`),
		call(2, "memory_fetch", `{"artifact_id":"a","locator":"l","mode":"publication","project_id":"demo"}`),
		call(3, "memory_fetch", `{"artifact_id":"a","locator":"l","mode":"working"}`),
	)

	require.Len(t, b.fetches, 1)
	assert.Equal(t, domain.FetchPublication, b.fetches[0].Mode)
	assert.Equal(t, domain.Scope{}, b.fetches[0].Scope, "publication mode stays ID-only")
	assert.Zero(t, b.statuses)
	assert.NotNil(t, decodeReply(t, lines[1]).Error, "a scoped publication fetch is still refused")
	assert.NotNil(t, decodeReply(t, lines[2]).Error, "working mode still needs task_id")
}

func TestMCPToolSchemasMakeProjectOptional(t *testing.T) {
	for _, tool := range mcpTools() {
		name := tool["name"].(string)
		schema := tool["inputSchema"].(map[string]any)
		assert.NotContains(t, schema["required"], "project_id", name)
		properties := schema["properties"].(map[string]any)
		if name == "memory_status" {
			continue
		}
		require.Contains(t, properties, "project_id", name)
		assert.Equal(t, projectDefault, properties["project_id"].(map[string]any)["description"], name)
		assert.Contains(t, tool["description"], "defaults to this credential's only", name)
	}
}

// projectsIdentity authenticates every bearer as an agent granted projects.
type projectsIdentity struct {
	remoteMCPIdentity
	projects []string
}

func (i projectsIdentity) Authenticate(context.Context, string) (domain.Principal, error) {
	return domain.Principal{ClientID: "agent-a", Role: domain.RoleAgent, ProjectIDs: i.projects, Capabilities: []string{"retrieval:read", "evidence:read", "candidate:write", "checkpoint:write", "status:read", "memory:export"}}, nil
}

// regrantedRetrieval authorizes against the client's current grant, which
// may have changed since the bearer was authenticated, as the real service's
// snapshot does.
type regrantedRetrieval struct {
	*remoteMCPServices
	current    []string
	authorized []string
}

func (s *regrantedRetrieval) Retrieve(ctx context.Context, p domain.Principal, r domain.RetrievalRequest) (domain.RetrievalResult, error) {
	s.authorized = append(s.authorized, r.Scope.ProjectID)
	if s.current != nil {
		p.ProjectIDs = s.current
	}
	err := service.Authorize(p, "retrieval:read", []string{r.Scope.ProjectID})
	domain.ObserveAccess(ctx, p, "retrieval:read", []string{r.Scope.ProjectID}, err == nil)
	if err != nil {
		return domain.RetrievalResult{}, err
	}
	return s.remoteMCPServices.Retrieve(ctx, p, r)
}

func remoteProjectsServer(t *testing.T, projects []string, retrieval *regrantedRetrieval, rec *accessRecorderFake) http.Handler {
	t.Helper()
	e, err := NewServer(projectsIdentity{projects: projects}, nil, retrieval.remoteMCPServices, retrieval.remoteMCPServices, retrieval, nil, retrieval.remoteMCPServices, nil, slog.New(slog.NewJSONHandler(io.Discard, nil)), WithRemoteMCP(), WithAccessAudit(rec))
	require.NoError(t, err)
	return e
}

func TestRemoteMCPInfersTheGrantsOnlyProject(t *testing.T) {
	rec := &accessRecorderFake{}
	retrieval := &regrantedRetrieval{remoteMCPServices: &remoteMCPServices{}}
	server := remoteProjectsServer(t, []string{"demo"}, retrieval, rec)

	payload, isError := httpToolPayload(t, mcpPost(server, toolCall("memory_search", `{"query":"deploy"}`), nil))

	assert.False(t, isError, payload)
	assert.Equal(t, []string{"demo"}, retrieval.authorized)
	assert.Equal(t, []string{"agent-a"}, retrieval.principals, "the project comes from the principal, not a status read")
	assert.Equal(t, [][]domain.AccessObservation{{{ClientID: "agent-a", ProjectID: "demo", Capability: "mcp:memory_search", Allowed: true}}}, toolRows(rec.seen), "the audit trail names the inferred project")
}

func TestRemoteMCPStillAuthorizesTheInferredProject(t *testing.T) {
	rec := &accessRecorderFake{}
	// The bearer was authenticated with demo, but the grant now covers only
	// other: the service's own check refuses the inferred project.
	retrieval := &regrantedRetrieval{remoteMCPServices: &remoteMCPServices{}, current: []string{"other"}}
	server := remoteProjectsServer(t, []string{"demo"}, retrieval, rec)

	payload, isError := httpToolPayload(t, mcpPost(server, toolCall("memory_search", `{"query":"deploy"}`), nil))

	assert.True(t, isError)
	assert.Equal(t, "forbidden", payload["error"].(map[string]any)["code"])
	assert.Equal(t, []string{"demo"}, retrieval.authorized, "only a granted project is ever inferred")
	assert.Equal(t, [][]domain.AccessObservation{{{ClientID: "agent-a", ProjectID: "demo", Capability: "mcp:memory_search", Allowed: false}}}, toolRows(rec.seen))
}

func TestRemoteMCPRefusesToInferAcrossSeveralProjects(t *testing.T) {
	for _, projects := range [][]string{{"demo", "other"}, {}} {
		rec := &accessRecorderFake{}
		retrieval := &regrantedRetrieval{remoteMCPServices: &remoteMCPServices{}}
		server := remoteProjectsServer(t, projects, retrieval, rec)

		response := mcpPost(server, toolCall("memory_search", `{"query":"deploy"}`), nil)

		assert.Contains(t, response.Body.String(), `"code":-32602`)
		assert.Contains(t, response.Body.String(), "project_id is required")
		assert.Empty(t, retrieval.authorized, "no service runs")
		assert.Empty(t, retrieval.principals)
	}
}

// defaultProjectServices record the scope each HTTP route hands its service,
// and authorize it like the real services.
type defaultProjectServices struct {
	scopes []domain.Scope
}

func (s *defaultProjectServices) authorize(p domain.Principal, capability string, scope domain.Scope) error {
	s.scopes = append(s.scopes, scope)
	return service.Authorize(p, capability, []string{scope.ProjectID})
}
func (s *defaultProjectServices) Retrieve(_ context.Context, p domain.Principal, r domain.RetrievalRequest) (domain.RetrievalResult, error) {
	if err := s.authorize(p, "retrieval:read", r.Scope); err != nil {
		return domain.RetrievalResult{}, err
	}
	return domain.RetrievalResult{SchemaVersion: "3", Chunks: []domain.EvidenceChunk{}}, nil
}
func (s *defaultProjectServices) FetchEvidence(_ context.Context, p domain.Principal, r domain.FetchRequest) (domain.RetrievalResult, error) {
	if err := s.authorize(p, "evidence:read", r.Scope); err != nil {
		return domain.RetrievalResult{}, err
	}
	return domain.RetrievalResult{SchemaVersion: "3", Chunks: []domain.EvidenceChunk{}}, nil
}
func (s *defaultProjectServices) Submit(_ context.Context, p domain.Principal, c domain.CandidateInput) (domain.ClaimRevision, error) {
	if err := s.authorize(p, "candidate:write", c.Scope); err != nil {
		return domain.ClaimRevision{}, err
	}
	return domain.ClaimRevision{ClaimID: c.ClaimID, Revision: "rev", Text: c.Text, Kind: c.Kind, Scope: c.Scope, Status: domain.ClaimCandidate}, nil
}
func (s *defaultProjectServices) Put(_ context.Context, p domain.Principal, _ string, c domain.Checkpoint) (domain.Checkpoint, error) {
	if err := s.authorize(p, "checkpoint:write", c.Scope); err != nil {
		return domain.Checkpoint{}, err
	}
	c.Revision = "r"
	return c, nil
}
func (s *defaultProjectServices) Get(context.Context, domain.Principal, string) (domain.Checkpoint, error) {
	return domain.Checkpoint{}, domain.ErrUnavailable
}
func (s *defaultProjectServices) Export(_ context.Context, p domain.Principal, scope domain.Scope, _ string) (service.ExportManifest, error) {
	if err := s.authorize(p, "memory:export", scope); err != nil {
		return service.ExportManifest{}, err
	}
	return service.ExportManifest{Scope: scope, Completeness: domain.CompletenessComplete}, nil
}

// scopelessRoutes name no project; each needs one.
var scopelessRoutes = []struct{ method, path, body string }{
	{"POST", "/v1/retrieval:orient", `{"scope":{}}`},
	{"POST", "/v1/retrieval:search", `{"scope":{"task_id":"task"},"query":"deploy"}`},
	{"GET", "/v1/evidence/a?locator=l&mode=working&task_id=task", ``},
	{"POST", "/v1/candidates", `{"claim_id":"c","text":"finding","kind":"finding","scope":{"task_id":"task"},"evidence":[],"depends_on":[],"applicability":{}}`},
	{"PUT", "/v1/checkpoints/cp", `{"scope":{"task_id":"task"},"objective":"resume","completed":[],"pending":[],"questions":[],"evidence_revision_ids":[]}`},
	{"POST", "/v1/exports", `{"scope":{}}`},
}

func serveDefaultProject(t *testing.T, projects []string, s *defaultProjectServices, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	server, err := NewServer(projectsIdentity{projects: projects}, nil, s, s, s, nil, nil, s, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	require.NoError(t, err)
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Authorization", "Bearer fixture")
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	return rec
}

func TestHTTPInfersTheCredentialsOnlyProject(t *testing.T) {
	for _, route := range scopelessRoutes {
		t.Run(route.method+" "+route.path, func(t *testing.T) {
			s := &defaultProjectServices{}

			rec := serveDefaultProject(t, []string{"demo"}, s, route.method, route.path, route.body)

			require.Less(t, rec.Code, 300, rec.Body.String())
			require.Len(t, s.scopes, 1)
			assert.Equal(t, "demo", s.scopes[0].ProjectID)
		})
	}
}

func TestHTTPRefusesToInferWithoutExactlyOneProject(t *testing.T) {
	for _, projects := range [][]string{{"demo", "other"}, {}} {
		for _, route := range scopelessRoutes {
			t.Run(route.method+" "+route.path, func(t *testing.T) {
				s := &defaultProjectServices{}

				rec := serveDefaultProject(t, projects, s, route.method, route.path, route.body)

				require.Equal(t, 400, rec.Code, rec.Body.String())
				var problem Problem
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &problem))
				assert.Equal(t, ProblemCode("invalid_input"), problem.Code)
				assert.Equal(t, "project_id is required.", problem.Message)
				assert.Empty(t, s.scopes, "no service runs")
			})
		}
	}
}

func TestHTTPStillAuthorizesTheInferredProject(t *testing.T) {
	// The principal lists a project it holds no capability on: the inferred
	// project goes through the service's authorization like a named one.
	s := &defaultProjectServices{}
	server, err := NewServer(lackingIdentity{}, nil, s, s, s, nil, nil, s, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	require.NoError(t, err)
	req := httptest.NewRequest("POST", "/v1/retrieval:search", strings.NewReader(`{"scope":{}}`))
	req.Header.Set("Authorization", "Bearer fixture")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	server.ServeHTTP(rec, req)

	assert.Equal(t, 403, rec.Code, rec.Body.String())
	require.Len(t, s.scopes, 1)
	assert.Equal(t, "demo", s.scopes[0].ProjectID)
}

func TestHTTPFetchPublicationNeverInfersAProject(t *testing.T) {
	s := &defaultProjectServices{}

	rec := serveDefaultProject(t, []string{"demo", "other"}, s, "GET", "/v1/evidence/a?locator=l", "")

	assert.Equal(t, 403, rec.Code, "publication mode is not refused for a missing project, and its scope stays empty")
	require.Len(t, s.scopes, 1)
	assert.Equal(t, domain.Scope{}, s.scopes[0])
}

type lackingIdentity struct{ remoteMCPIdentity }

func (lackingIdentity) Authenticate(context.Context, string) (domain.Principal, error) {
	return domain.Principal{ClientID: "agent-a", Role: domain.RoleAgent, ProjectIDs: []string{"demo"}, Capabilities: []string{"status:read"}}, nil
}

func TestDefaultProject(t *testing.T) {
	for _, tc := range []struct {
		named      string
		authorized []string
		want       string
		err        error
	}{
		{"named", []string{"demo"}, "named", nil},
		{"named", []string{"a", "b"}, "named", nil},
		{"", []string{"demo"}, "demo", nil},
		{"", []string{"a", "b"}, "", domain.ErrProjectRequired},
		{"", nil, "", domain.ErrProjectRequired},
		{"", []string{" "}, "", domain.ErrProjectRequired},
	} {
		got, err := domain.DefaultProject(tc.named, tc.authorized)
		assert.Equal(t, tc.want, got)
		assert.True(t, errors.Is(err, tc.err), "%v", err)
		if err != nil {
			assert.ErrorIs(t, err, domain.ErrInvalidInput, "a missing project is invalid input")
		}
	}
}
