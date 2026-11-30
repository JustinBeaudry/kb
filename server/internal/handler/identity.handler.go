package handler

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/JustinBeaudry/kb/server/internal/domain"
	"github.com/JustinBeaudry/kb/server/internal/service"
	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"
	validator "github.com/oapi-codegen/echo-middleware"
)

type IdentityService interface {
	Authenticator
	Enroll(context.Context, domain.Principal, service.EnrollInput) (service.ClientCredential, error)
	Revoke(context.Context, domain.Principal, string) error
}
type IdentityHandler struct {
	StrictServerInterface
	identity    IdentityService
	capture     CaptureService
	checkpoints CheckpointService
	memory      MemoryService
	retrieval   RetrievalService
	policy      PolicyService
	status      StatusService
	transfer    TransferService
	decisions   DecisionService
	clips       ClipService
	remoteMCP   bool
	access      AccessRecorder
}

var _ StrictServerInterface = (*IdentityHandler)(nil)

type StatusService interface {
	Status(context.Context, domain.Principal) (domain.Status, error)
}

// NewServer composes every implemented route, including the authoritative
// status service that MCP and HTTP share.
func NewServer(i IdentityService, c CaptureService, t CheckpointService, m MemoryService, r RetrievalService, p PolicyService, s StatusService, x TransferService, l *slog.Logger, opts ...ServerOption) (*echo.Echo, error) {
	return configuredServer(i, c, t, m, r, p, s, x, l, opts...)
}
func NewIdentityServer(identity IdentityService, logger *slog.Logger) (*echo.Echo, error) {
	return newMemoryServer(identity, nil, nil, logger)
}
func newMemoryServer(identity IdentityService, capture CaptureService, checkpoints CheckpointService, logger *slog.Logger) (*echo.Echo, error) {
	return configuredMemoryServer(identity, capture, checkpoints, nil, nil, nil, logger)
}
func configuredMemoryServer(identity IdentityService, capture CaptureService, checkpoints CheckpointService, memory MemoryService, retrieval RetrievalService, policy PolicyService, logger *slog.Logger) (*echo.Echo, error) {
	return configuredServer(identity, capture, checkpoints, memory, retrieval, policy, nil, nil, logger)
}
func configuredServer(identity IdentityService, capture CaptureService, checkpoints CheckpointService, memory MemoryService, retrieval RetrievalService, policy PolicyService, status StatusService, transfer TransferService, logger *slog.Logger, opts ...ServerOption) (*echo.Echo, error) {
	spec, err := GetSpec()
	if err != nil {
		return nil, domain.ErrUnavailable
	}
	impl := &IdentityHandler{identity: identity, capture: capture, checkpoints: checkpoints, memory: memory, retrieval: retrieval, policy: policy, status: status, transfer: transfer}
	for _, opt := range opts {
		opt(impl)
	}
	e := echo.New()
	e.HideBanner = true
	e.HidePort = true
	e.HTTPErrorHandler = func(err error, c echo.Context) {
		if c.Response().Committed {
			return
		}
		if he, ok := err.(*echo.HTTPError); ok && he.Code == 413 {
			action := "Limit request bodies to 65536 bytes."
			switch c.Path() {
			case "/v1/clips":
				action = "Limit clip Markdown to 8388608 decoded bytes."
			case "/v1/clips/:id\\:complete":
				action = "Limit clip completion frames to 524288 bytes."
			case "/v1/artifacts":
				action = "Split evidence into chunks of at most 8388608 decoded bytes."
			case "/v1/candidates", RemoteMCPPath:
				action = "Limit request bodies to " + strconv.Itoa(domain.MaxNoteWireBytes) + " bytes; a claim's text may be at most " + strconv.Itoa(domain.MaxClaimTextBytes) + " bytes."
			}
			_ = writeProblem(c, 413, "invalid_input", "Request too large.", action)
			return
		}
		_ = problem(c, err)
	}
	e.Use(requestMetadata(logger), middleware.RecoverWithConfig(middleware.RecoverConfig{DisablePrintStack: true, LogErrorFunc: func(c echo.Context, _ error, _ []byte) error {
		domain.MarkEffectUncertain(c.Request().Context())
		return domain.ErrUnavailable
	}}), func(next echo.HandlerFunc) echo.HandlerFunc {
		small := middleware.BodyLimit("64K")(next)
		clipStage := middleware.BodyLimit(strconv.Itoa(domain.MaxClipStageWireBytes))(next)
		clipComplete := middleware.BodyLimit(strconv.Itoa(domain.MaxClipCompleteWireBytes))(next)
		artifact := middleware.BodyLimit("11206656")(next)
		// A claim's text may be a whole note (domain.MaxClaimTextBytes), with
		// room for JSON escaping and the rest of the request.
		note := middleware.BodyLimit(strconv.Itoa(domain.MaxNoteWireBytes))(next)
		return func(c echo.Context) error {
			if impl.clips != nil && c.Request().Method == "POST" {
				switch c.Path() {
				case "/v1/clips":
					return clipStage(c)
				case "/v1/clips/:id\\:complete":
					return clipComplete(c)
				}
			}
			if capture != nil && c.Request().Method == "POST" && c.Path() == "/v1/artifacts" {
				return artifact(c)
			}
			if c.Request().Method == "POST" && (c.Path() == "/v1/candidates" || c.Path() == RemoteMCPPath) {
				return note(c)
			}
			return small(c)
		}
	}, middleware.ContextTimeout(10*time.Second), authentication(identity, impl.access))
	// Authentication runs before validation. kin-openapi must not re-interpret the
	// already authenticated principal or treat submitted fields as authority.
	// /mcp carries JSON-RPC, which the OpenAPI document does not describe; the
	// MCP dispatcher validates its own frames strictly.
	e.Use(validator.OapiRequestValidatorWithOptions(spec, &validator.Options{Skipper: func(c echo.Context) bool { return c.Path() == RemoteMCPPath }, Options: openapi3filter.Options{AuthenticationFunc: func(context.Context, *openapi3filter.AuthenticationInput) error { return nil }}, ErrorHandler: func(c echo.Context, he *echo.HTTPError) error {
		if he.Code == 404 {
			return problem(c, domain.ErrUnavailable)
		}
		return invalidInputProblem(c, validationField(he.Internal))
	}}))
	strict := NewStrictHandler(impl, nil)

	wrapper := ServerInterfaceWrapper{Handler: strict}
	if policy != nil {
		e.GET("/v1/policies/:project", wrapper.GetPolicy)
	}
	e.POST("/v1/clients", wrapper.EnrollClient, Capability("clients:manage", nil))
	e.POST("/v1/clients/:id\\:revoke", wrapper.RevokeClient, Capability("clients:manage", nil))
	e.GET("/v1/status", wrapper.GetStatus, Capability("status:read", nil))
	if impl.clips != nil {
		e.POST("/v1/clips", wrapper.StageClip)
		e.GET("/v1/clips", wrapper.ListClips)
		e.GET("/v1/clips/:id", wrapper.FetchClip)
		e.POST("/v1/clips/:id\\:complete", wrapper.CompleteClip)
	}
	if capture != nil {
		e.POST("/v1/artifacts", wrapper.StageArtifact)
		e.POST("/v1/artifacts/:id\\:complete", wrapper.CompleteArtifact)
		e.POST("/v1/events\\:append", wrapper.AppendEvents)
	}
	if checkpoints != nil {
		e.PUT("/v1/checkpoints/:id", wrapper.PutCheckpoint)
		e.GET("/v1/checkpoints/:id", wrapper.GetCheckpoint)
	}
	if memory != nil {
		e.POST("/v1/candidates", wrapper.SubmitCandidate)
	}
	if impl.decisions != nil {
		e.POST("/v1/decisions/:id\\:respond", wrapper.RespondDecision)
	}
	if retrieval != nil {
		e.POST("/v1/retrieval\\:orient", wrapper.OrientMemory)
		e.POST("/v1/retrieval\\:search", wrapper.SearchMemory)
		e.GET("/v1/evidence/:id", wrapper.FetchEvidence)
	}
	if transfer != nil {
		e.POST("/v1/exports", wrapper.ExportMemory)
	}
	if impl.remoteMCP && retrieval != nil && memory != nil && checkpoints != nil && status != nil {
		newRemoteMCP(retrieval, memory, checkpoints, status, impl.clips).register(e)
	}
	e.Any("/*", func(c echo.Context) error { return problem(c, domain.ErrUnavailable) })
	return e, nil
}
func (h *IdentityHandler) EnrollClient(ctx context.Context, request EnrollClientRequestObject) (EnrollClientResponseObject, error) {
	if request.Body == nil {
		return nil, domain.ErrInvalidInput
	}
	body := request.Body
	capabilities := make([]string, len(body.Capabilities))
	for i, capability := range body.Capabilities {
		capabilities[i] = string(capability)
	}
	var ttl time.Duration
	if body.TtlSeconds != nil {
		ttl = time.Duration(*body.TtlSeconds) * time.Second
	}
	credential, err := h.identity.Enroll(ctx, principal(ctx), service.EnrollInput{ClientID: body.Id, Role: domain.Role(body.Role), ProjectIDs: body.ProjectIds, Capabilities: capabilities, TTL: ttl})
	if err != nil {
		return nil, err
	}
	p := credential.Principal
	return EnrollClient201JSONResponse{SchemaVersion: "3", Bearer: credential.Bearer, Client: Client{Id: p.ClientID, Role: Role(p.Role), ProjectIds: p.ProjectIDs, Capabilities: p.Capabilities, AuthEpoch: int64(p.AuthEpoch), ExpiresAt: credential.ExpiresAt}}, nil
}
func (h *IdentityHandler) RevokeClient(ctx context.Context, request RevokeClientRequestObject) (RevokeClientResponseObject, error) {
	if err := h.identity.Revoke(ctx, principal(ctx), request.Id); err != nil {
		return nil, err
	}
	return RevokeClient200JSONResponse{SchemaVersion: "3", Receipt: Receipt{Id: "revocation", State: "revoked"}}, nil
}
func (h *IdentityHandler) GetStatus(ctx context.Context, _ GetStatusRequestObject) (GetStatusResponseObject, error) {
	p := principal(ctx)
	if h.status != nil {
		s, err := h.status.Status(ctx, p)
		if err != nil {
			return nil, err
		}
		out := GetStatus200JSONResponse{SchemaVersion: "3", ConnectionState: StatusResultConnectionState(s.ConnectionState), AuthorizedProjectIds: stringsAPI(s.AuthorizedProjectIDs), AuthorizedCapabilities: stringsAPI(s.AuthorizedCapabilities), CapabilityGaps: stringsAPI(s.CapabilityGaps)}
		if s.MaxRevisionBytes > 0 {
			out.MaxRevisionBytes = &s.MaxRevisionBytes
		}
		if d := s.Dreaming; d != nil {
			out.Dreaming = &DreamingStatus{State: DreamingStatusState(d.State), PendingJobs: d.PendingJobs, ReasonCodes: stringsAPI(d.ReasonCodes), DailyCapMicroUsd: int(d.DailyCapMicroUSD), CommittedMicroUsd: int(d.CommittedMicroUSD), UnreconciledReservations: d.UnreconciledReservations}
		}
		return out, nil
	}
	// Compositions without the graph-backed status service report request grants.
	gaps := []string{"recovery_unavailable"}
	if h.retrieval == nil {
		gaps = append(gaps, "retrieval_unavailable")
	}
	if h.capture == nil {
		gaps = append(gaps, "capture_unavailable")
	}
	return GetStatus200JSONResponse{SchemaVersion: "3", ConnectionState: StatusResultConnectionStateAvailable, AuthorizedProjectIds: p.ProjectIDs, AuthorizedCapabilities: p.Capabilities, CapabilityGaps: gaps}, nil
}

var safePointerSegment = regexp.MustCompile(`^[A-Za-z0-9_]{1,64}$`)

// validationField returns the JSON pointer of the first failing request body
// property. Segments are schema property names or array indexes; a segment that
// is not a plain identifier (for example an attacker-chosen unknown key) drops
// the whole pointer, so submitted text is never echoed.
func validationField(err error) *string {
	var request *openapi3filter.RequestError
	if !errors.As(err, &request) || request.RequestBody == nil {
		return nil
	}
	var schema *openapi3.SchemaError
	if !errors.As(request.Err, &schema) {
		return nil
	}
	segments := schema.JSONPointer()
	if len(segments) == 0 || len(segments) > 8 {
		return nil
	}
	for _, segment := range segments {
		if !safePointerSegment.MatchString(segment) {
			return nil
		}
	}
	field := "/" + strings.Join(segments, "/")
	return &field
}

func invalidInputProblem(c echo.Context, field *string) error {
	p := problemFor(domain.ErrInvalidInput)
	if field == nil {
		return writeProblem(c, p.status, p.code, p.message, p.action)
	}
	id, _ := c.Get("request_id").(string)
	if id == "" {
		id = rand.Text()
	}
	return c.JSON(p.status, Problem{SchemaVersion: "3", Type: "about:blank", Title: http.StatusText(p.status), Status: p.status, Code: ProblemCode(p.code), Message: p.message, Action: "Fix the request field named in field; see the documented request schema.", RequestId: id, Runbook: "memory-operations#identity", Field: field})
}
