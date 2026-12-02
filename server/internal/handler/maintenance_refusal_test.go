package handler

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/JustinBeaudry/kb/server/internal/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRefusedPublicRequestGetsMaintenanceProblem(t *testing.T) {
	a := &guardAdmission{denied: true}
	var reached bool
	var logs bytes.Buffer
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true })
	h := GuardPublicAPI(platform.AdmittedHandlerRefusing(a, "api", next, RefuseAPIMaintenance(slog.New(slog.NewJSONHandler(&logs, nil)))), guardLogger())
	response := httptest.NewRecorder()
	h.ServeHTTP(response, guardRequest())

	assert.False(t, reached)
	assert.Equal(t, http.StatusServiceUnavailable, response.Code)
	assert.Equal(t, "30", response.Header().Get("Retry-After"))
	assert.Equal(t, "application/json; charset=UTF-8", response.Header().Get("Content-Type"))
	var problem Problem
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &problem))
	assert.Equal(t, ProblemSchemaVersion("3"), problem.SchemaVersion)
	assert.Equal(t, ProblemCode("unavailable"), problem.Code)
	assert.Contains(t, problem.Message, "maintenance")
	assert.Contains(t, problem.Action, "kb-supervisor")
	require.NotNil(t, problem.RetryAfterSeconds)
	assert.Equal(t, 30, *problem.RetryAfterSeconds)
	assert.NotEmpty(t, problem.RequestId)
	assert.Equal(t, problem.RequestId, response.Header().Get("X-Request-Id"))
	assert.Contains(t, logs.String(), `"msg":"http_request"`)
	assert.Contains(t, logs.String(), `"status":503`)
	assert.Zero(t, a.finished.Load())
}

func TestStartupRefusalsPreventCachingBeforeTheRuntimeIsReady(t *testing.T) {
	for _, path := range []string{"/v1/status", "/mcp"} {
		t.Run(path, func(t *testing.T) {
			response := httptest.NewRecorder()
			RefuseAPIMaintenance(nil).ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
			assert.Equal(t, http.StatusServiceUnavailable, response.Code)
			assert.Equal(t, "no-store", response.Result().Header.Get("Cache-Control"))
		})
	}
}

func TestIsPublicAPIPath(t *testing.T) {
	for path, want := range map[string]bool{"/v1": true, "/v1/memories": true, "/mcp": true, "/mcp/": true, "/readyz": false, "/livez": false, "/v10": false, "/mcpx": false, "/oauth/token": false, "/.well-known/oauth-authorization-server": false} {
		assert.Equal(t, want, IsPublicAPIPath(path), path)
	}
}
