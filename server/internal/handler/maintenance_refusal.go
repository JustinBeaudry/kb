package handler

import (
	"crypto/rand"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/JustinBeaudry/kb/server/internal/domain"
)

// maintenanceRetrySeconds is how long a refused client waits before asking
// again: long enough for a restart to finish, short enough to notice a reopen.
const maintenanceRetrySeconds = 30

// RefuseAPIMaintenance answers an HTTP API or MCP request that maintenance
// admission refused with the documented Problem, so a client or agent reads
// why kb refused instead of a readiness document it does not expect.
func RefuseAPIMaintenance(logger *slog.Logger) http.HandlerFunc {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		id := domain.RequestID(r.Context())
		if id == "" {
			id = rand.Text()
		}
		detail := problemFor(domain.ErrMaintenance)
		retry := maintenanceRetrySeconds
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Request-Id", id)
		w.Header().Set("Content-Type", "application/json; charset=UTF-8")
		w.Header().Set("Retry-After", strconv.Itoa(maintenanceRetrySeconds))
		w.WriteHeader(detail.status)
		_ = json.NewEncoder(w).Encode(Problem{SchemaVersion: "3", Type: "about:blank", Title: http.StatusText(detail.status), Status: detail.status, Code: ProblemCode(detail.code), Message: detail.message, Action: detail.action, RequestId: id, Runbook: "recovery#failure-diagnosis-and-capacity", RetryAfterSeconds: &retry})
		logger.InfoContext(r.Context(), "http_request", "request_id", id, "method", r.Method, "status", detail.status, "duration_ms", max(0, time.Since(started).Milliseconds()))
	}
}

// IsPublicAPIPath reports whether path belongs to the HTTP API or remote MCP,
// whose clients read Problem documents rather than readiness documents.
func IsPublicAPIPath(path string) bool {
	return path == "/v1" || strings.HasPrefix(path, "/v1/") || path == RemoteMCPPath || strings.HasPrefix(path, RemoteMCPPath+"/")
}
