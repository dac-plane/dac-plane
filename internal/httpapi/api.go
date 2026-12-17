// Package httpapi serves Surface API v1 (ADR-0007): JSON over HTTP under
// /v1/tenants/{tenant}, described by contracts/openapi/surface-v1.yaml.
//
// It is a thin transport over internal/application. Each handler
// authenticates the caller for the tenant in the path, decodes and validates
// the body, calls one application function and maps its result or error. No
// handler reads or writes the store or holds a lifecycle rule. Serving the
// handler on a listener with TLS is the job of the process (ADR-0009).
package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dac-plane/dac-plane/internal/application"
	"github.com/dac-plane/dac-plane/internal/authn"
	"github.com/dac-plane/dac-plane/internal/identity"
	"github.com/dac-plane/dac-plane/internal/ids"
	"github.com/dac-plane/dac-plane/internal/lifecycle"
)

const (
	maxBodyBytes           = 64 << 10
	maxSubmitTaskBodyBytes = 1 << 20
	// maxAgentBodyBytes fits a profile at its character bounds even when every
	// character is four bytes, or escaped as a surrogate pair.
	maxAgentBodyBytes = 1 << 20
	maxIdempotencyKey = 128
	defaultPageSize   = 100
	prefix            = "/v1/tenants/{tenant}"
)

// Authenticator establishes the principal of a request for one tenant.
// *authn.Authenticator implements it.
type Authenticator interface {
	Authenticate(ctx context.Context, token string, tenant ids.TenantID) (identity.AuthorizationContext, error)
}

// Options tune the API. Zero values take the defaults.
type Options struct {
	// Now supplies command time; defaults to time.Now.
	Now func() time.Time
	// PollInterval is how often an event stream checks for new events.
	PollInterval time.Duration
	// Heartbeat is how often an idle event stream sends a comment.
	Heartbeat time.Duration
	// StreamLifetime bounds one event stream connection; the client resumes
	// with Last-Event-ID and is authenticated again.
	StreamLifetime time.Duration
	// Connectors resolves connector ports for the requests a connection makes
	// outside any attempt. Without it those requests answer
	// connector-unavailable.
	Connectors application.ConnectorPorts
	// ArtifactStores resolves artifact store ports for downloads (ADR-0025).
	ArtifactStores application.ConnectorPorts
	// ArtifactDownloads fetches the stores' presigned reads. Without it
	// artifact records are served and their content answers
	// artifact-unavailable.
	ArtifactDownloads *ArtifactFetcher
	// A2APublicOrigin enables agent card discovery links for active records.
	A2APublicOrigin string
	// ProvisionerPrincipals restricts dedicated service principals to the
	// routes required for agent provisioning and delegated work.
	ProvisionerPrincipals []ids.PrincipalID
}

// API is the Surface API handler.
type API struct {
	pool         *pgxpool.Pool
	auth         Authenticator
	logger       *slog.Logger
	options      Options
	provisioners map[ids.PrincipalID]bool
	a2a          *url.URL
	mux          *http.ServeMux
}

// New returns the Surface API.
func New(pool *pgxpool.Pool, auth Authenticator, logger *slog.Logger, options Options) (*API, error) {
	if pool == nil || auth == nil || logger == nil {
		return nil, errors.New("httpapi: pool, authenticator and logger are required")
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	if options.PollInterval <= 0 {
		options.PollInterval = time.Second
	}
	if options.Heartbeat <= 0 {
		options.Heartbeat = 15 * time.Second
	}
	if options.StreamLifetime <= 0 {
		options.StreamLifetime = 10 * time.Minute
	}
	api := &API{pool: pool, auth: auth, logger: logger, options: options, mux: http.NewServeMux()}
	api.provisioners = make(map[ids.PrincipalID]bool, len(options.ProvisionerPrincipals))
	for _, principal := range options.ProvisionerPrincipals {
		api.provisioners[principal] = true
	}
	if options.A2APublicOrigin != "" {
		origin, err := url.Parse(options.A2APublicOrigin)
		if err != nil || origin.Scheme != "https" || origin.Hostname() == "" || origin.User != nil ||
			(origin.Path != "" && origin.EscapedPath() != "/") || origin.RawQuery != "" || origin.ForceQuery || origin.Fragment != "" {
			return nil, errors.New("DAC_A2A_PUBLIC_ORIGIN must be a plain HTTPS origin")
		}
		api.a2a = origin
	}
	for _, route := range api.routes() {
		api.mux.Handle(route.pattern, route.handler)
	}
	return api, nil
}

// ServeHTTP implements http.Handler.
func (a *API) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mux.ServeHTTP(w, r)
}

type route struct {
	pattern string
	handler http.Handler
}

// Routes lists every pattern the API serves, for the contract conformance
// test.
func (a *API) Routes() []string {
	var patterns []string
	for _, route := range a.routes() {
		patterns = append(patterns, route.pattern)
	}
	return patterns
}

func (a *API) routes() []route {
	return []route{
		{"GET " + prefix + "/tasks", a.provisionerRoute(a.listTasks)},
		{"GET " + prefix + "/providers", a.authenticated(a.listProviders)},
		{"POST " + prefix + "/tasks", a.provisionerRoute(a.submitTask)},
		{"GET " + prefix + "/tasks/{task}", a.provisionerRoute(a.getTask)},
		{"POST " + prefix + "/tasks/{task}/spend-assertions", a.authenticated(a.assertSpend)},
		{"POST " + prefix + "/tasks/{task}/cancel", a.provisionerRoute(a.cancelTask)},
		{"POST " + prefix + "/tasks/{task}/reviews", a.provisionerRoute(a.reviewResult)},
		{"GET " + prefix + "/tasks/{task}/attempts/{attempt}", a.authenticated(a.getAttempt)},
		{"GET " + prefix + "/tasks/{task}/revisions/{revision}", a.authenticated(a.getRevision)},
		{"GET " + prefix + "/tasks/{task}/artifacts/{artifact}", a.provisionerRoute(a.getArtifact)},
		{"GET " + prefix + "/tasks/{task}/artifacts/{artifact}/content", a.provisionerRoute(a.getArtifactContent)},
		{"GET " + prefix + "/tasks/{task}/events", a.provisionerRoute(a.taskEvents)},
		{"GET " + prefix + "/attention", a.authenticated(a.listAttention)},
		{"GET " + prefix + "/attention/{attention}", a.provisionerRoute(a.getAttention)},
		{"GET " + prefix + "/attention/{attention}/connector-call", a.provisionerRoute(a.getConnectorProposal)},
		{"GET " + prefix + "/attention/{attention}/action-proposal", a.provisionerRoute(a.getActionProposal)},
		{"GET " + prefix + "/attention/{attention}/question", a.provisionerRoute(a.getQuestion)},
		{"POST " + prefix + "/attention/{attention}/decisions", a.provisionerRoute(a.decide)},
		{"GET " + prefix + "/events", a.authenticated(a.tenantEvents)},
		{"POST " + prefix + "/agents", a.provisionerRoute(a.createAgent)},
		{"GET " + prefix + "/agents", a.provisionerRoute(a.listAgents)},
		{"GET " + prefix + "/agents/{agent}", a.provisionerRoute(a.getAgent)},
		{"PUT " + prefix + "/agents/{agent}", a.provisionerRoute(a.reviseAgent)},
		{"POST " + prefix + "/agents/{agent}/suspend", a.provisionerRoute(a.suspendAgent)},
		{"POST " + prefix + "/agents/{agent}/resume", a.provisionerRoute(a.resumeAgent)},
		{"POST " + prefix + "/agents/{agent}/retire", a.provisionerRoute(a.retireAgent)},
		{"GET " + prefix + "/agents/{agent}/revisions/{revision}", a.provisionerRoute(a.getAgentRevision)},
		{"POST " + prefix + "/migration-passes", a.authenticated(a.createMigration)},
		{"GET " + prefix + "/migration-passes/{migration}", a.authenticated(a.getMigration)},
		{"POST " + prefix + "/migration-passes/{migration}/preview", a.authenticated(a.previewMigration)},
		{"POST " + prefix + "/migration-passes/{migration}/hold", a.authenticated(a.holdMigration)},
		{"POST " + prefix + "/migration-passes/{migration}/release", a.authenticated(a.releaseMigration)},
		{"POST " + prefix + "/migration-passes/{migration}/execute", a.authenticated(a.executeMigration)},
		{"POST " + prefix + "/migration-passes/{migration}/cancel", a.authenticated(a.cancelMigration)},
		{"POST " + prefix + "/authority-grants/{grant}/revoke", a.authenticated(a.revokeAuthority)},
		{"POST " + prefix + "/connections", a.authenticated(a.createConnection)},
		{"GET " + prefix + "/connections", a.authenticated(a.listConnections)},
		{"GET " + prefix + "/connections/{connection}", a.authenticated(a.getConnection)},
		{"POST " + prefix + "/connections/{connection}/authorize", a.authenticated(a.authorizeConnection)},
		{"POST " + prefix + "/connections/{connection}/complete", a.authenticated(a.completeConnection)},
		{"POST " + prefix + "/connections/{connection}/remove", a.authenticated(a.removeConnection)},
		{"GET " + prefix + "/connections/{connection}/tools", a.authenticated(a.listConnectionTools)},
		{"POST " + prefix + "/connections/{connection}/grants", a.authenticated(a.grantConnection)},
		{"GET " + prefix + "/connections/{connection}/grants", a.authenticated(a.listConnectionGrants)},
		{"GET " + prefix + "/connection-grants/{grant}", a.authenticated(a.getConnectionGrant)},
		{"POST " + prefix + "/connection-grants/{grant}/revoke", a.authenticated(a.revokeConnectionGrant)},
	}
}

// handlerFunc is a handler that receives the authenticated actor and returns
// an error for the API to map, after writing nothing.
type handlerFunc func(w http.ResponseWriter, r *http.Request, actor identity.AuthorizationContext) error

func (a *API) authenticated(next handlerFunc) http.Handler {
	return a.authenticate(next, false)
}

// provisionerRoute opts a route into the dedicated service principal's scope.
func (a *API) provisionerRoute(next handlerFunc) http.Handler {
	return a.authenticate(next, true)
}

// authenticate validates the bearer before applying any route restriction.
func (a *API) authenticate(next handlerFunc, allowProvisioner bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tenant, err := ids.Parse[ids.Tenant](r.PathValue("tenant"))
		if err != nil {
			a.problem(w, r, errUnauthenticated)
			return
		}
		token, ok := authn.BearerToken(r.Header.Get("Authorization"))
		if !ok {
			a.problem(w, r, errUnauthenticated)
			return
		}
		actor, err := a.auth.Authenticate(r.Context(), token, tenant)
		if err != nil {
			if !errors.Is(err, authn.ErrUnauthenticated) {
				a.logger.ErrorContext(r.Context(), "authentication failed", "error", err)
				a.problem(w, r, err)
				return
			}
			a.problem(w, r, errUnauthenticated)
			return
		}
		principal := actor.Principal()
		if a.provisioners[principal.ID] && (!allowProvisioner || principal.Kind != identity.PrincipalService) {
			a.problem(w, r, application.ErrUnauthorized)
			return
		}
		if err := next(w, r, actor); err != nil {
			a.problem(w, r, err)
		}
	})
}

var (
	errUnauthenticated     = errors.New("unauthenticated")
	errMalformedJSON       = errors.New("malformed JSON body")
	errMissingKey          = errors.New("Idempotency-Key is required")
	errMissingPrecondition = errors.New("If-Match is required")
	errMalformedHeader     = errors.New("malformed request header")
)

// pathID parses a path identifier. A malformed identifier names nothing the
// caller may see, so it is not found.
func pathID[K any](r *http.Request, name string) (ids.ID[K], error) {
	id, err := ids.Parse[K](r.PathValue(name))
	if err != nil {
		return ids.ID[K]{}, application.ErrNotFound
	}
	return id, nil
}

// decode reads a JSON body strictly: one object, no unknown fields, within
// the size limit, then validates it.
func decode[T interface{ Validate() error }](r *http.Request) (T, error) {
	return decodeLimited[T](r, maxBodyBytes)
}

func decodeLimited[T interface{ Validate() error }](r *http.Request, limit int64) (T, error) {
	var body T
	data, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil || int64(len(data)) > limit {
		return body, errMalformedJSON
	}
	// Exactly one JSON object and nothing after it: null, arrays and
	// trailing tokens are malformed, not an empty body.
	if trimmed := bytes.TrimLeft(data, " \t\r\n"); len(trimmed) == 0 || trimmed[0] != '{' {
		return body, errMalformedJSON
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		return body, errMalformedJSON
	}
	if err := decoder.Decode(&json.RawMessage{}); !errors.Is(err, io.EOF) {
		return body, errMalformedJSON
	}
	return body, body.Validate()
}

// command builds the command envelope from the Idempotency-Key and, when
// conditional, the If-Match version.
func command(r *http.Request, actor identity.AuthorizationContext, conditional bool) (application.Command, error) {
	key := r.Header.Get("Idempotency-Key")
	if key == "" {
		return application.Command{}, errMissingKey
	}
	if len(key) > maxIdempotencyKey {
		return application.Command{}, errMalformedHeader
	}
	cmd := application.Command{Actor: actor, Nonce: key}
	if !conditional {
		return cmd, nil
	}
	version, err := ifMatch(r.Header.Get("If-Match"))
	if err != nil {
		return application.Command{}, err
	}
	cmd.ExpectedVersion = version
	return cmd, nil
}

// ifMatch parses one strong entity tag carrying a record version.
func ifMatch(header string) (uint64, error) {
	if header == "" {
		return 0, errMissingPrecondition
	}
	if len(header) < 3 || header[0] != '"' || header[len(header)-1] != '"' {
		return 0, errMalformedHeader
	}
	version, err := strconv.ParseUint(header[1:len(header)-1], 10, 64)
	if err != nil || version == 0 || version > math.MaxInt64 {
		return 0, errMalformedHeader
	}
	return version, nil
}

func etag(version uint64) string {
	return `"` + strconv.FormatUint(version, 10) + `"`
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// problemFor maps an error to its RFC 9457 problem. Details are fixed text
// per category: nothing from the request, a token or an internal error is
// echoed.
func problemFor(err error) Problem {
	var refusal *lifecycle.TransitionError
	switch {
	case errors.Is(err, errUnauthenticated), errors.Is(err, authn.ErrUnauthenticated):
		return newProblem(http.StatusUnauthorized, "unauthenticated", "Unauthenticated", "")
	case errors.Is(err, errMalformedJSON):
		return newProblem(http.StatusBadRequest, "malformed-body", "Malformed request body", "The body must be one JSON object with only documented fields.")
	case errors.Is(err, errMissingKey):
		return newProblem(http.StatusBadRequest, "idempotency-key-required", "Idempotency-Key is required", "")
	case errors.Is(err, errMalformedHeader):
		return newProblem(http.StatusBadRequest, "malformed-header", "Malformed request header", "")
	case errors.Is(err, application.ErrUnauthorized):
		return newProblem(http.StatusForbidden, "forbidden", "Forbidden", "")
	case errors.Is(err, application.ErrNotFound):
		return newProblem(http.StatusNotFound, "not-found", "Not found", "")
	case errors.As(err, &refusal) && refusal.Code == lifecycle.RejectUnauthorizedActor:
		return newProblem(http.StatusForbidden, "forbidden", "Forbidden", "")
	case errors.As(err, &refusal) && refusal.Code == lifecycle.RejectVersionConflict:
		return newProblem(http.StatusPreconditionFailed, "stale-version", "Stale version", "Read the resource again and retry with its current ETag.")
	case errors.As(err, &refusal):
		return newProblem(http.StatusConflict, "refused", "Refused by the lifecycle", string(refusal.Code))
	case errors.Is(err, errMissingPrecondition):
		return newProblem(http.StatusPreconditionRequired, "precondition-required", "If-Match is required", "")
	case errors.Is(err, application.ErrPayloadMismatch):
		return newProblem(http.StatusUnprocessableEntity, "idempotency-key-reused", "Idempotency-Key is already used", "The key was used with a different request.")
	case errors.Is(err, application.ErrNoHarness):
		return newProblem(http.StatusUnprocessableEntity, "no-harness", "No qualified harness for the provider", "")
	case errors.Is(err, application.ErrNoEnvironment):
		return newProblem(http.StatusUnprocessableEntity, "no-environment-provider", "No registered environment provider", "")
	case errors.Is(err, application.ErrNoRuntime):
		return newProblem(http.StatusUnprocessableEntity, "no-runtime-provider", "No registered runtime provider", "")
	case errors.Is(err, application.ErrNoAgent):
		return newProblem(http.StatusUnprocessableEntity, "no-agent", "No active agent", "")
	case errors.Is(err, application.ErrAgentNameTaken):
		return newProblem(http.StatusConflict, "agent-name-taken", "Agent name is taken", "Another active agent of this tenant has this name.")
	case errors.Is(err, application.ErrNoConnector):
		return newProblem(http.StatusUnprocessableEntity, "no-connector-provider", "No registered connector provider", "")
	case errors.Is(err, application.ErrArtifactUnavailable):
		return newProblem(http.StatusServiceUnavailable, "artifact-unavailable", "The artifact's content cannot be read now", "The record stays readable. Retry later; the store may be connected to another replica or not offer downloads.")
	case errors.Is(err, errArtifactMismatch):
		return newProblem(http.StatusBadGateway, "artifact-mismatch", "The store's bytes differ from the admitted artifact", "")
	case errors.Is(err, application.ErrConnectorUnavailable):
		return newProblem(http.StatusServiceUnavailable, "connector-unavailable", "The connector is not reachable", "Retry the request with the same idempotency key.")
	case errors.Is(err, application.ErrAuthorizationPending):
		return newProblem(http.StatusConflict, "authorization-pending", "Consent is not complete", "The owner has not finished consent at the connector.")
	case errors.Is(err, application.ErrAuthorizationFailed):
		return newProblem(http.StatusUnprocessableEntity, "authorization-failed", "Consent failed", "Start consent again with a new authorization URL.")
	case errors.Is(err, application.ErrUnknownTool):
		return newProblem(http.StatusUnprocessableEntity, "unknown-tool", "The connector offers no such tool", "")
	case errors.Is(err, application.ErrGrantTarget):
		return newProblem(http.StatusUnprocessableEntity, "invalid-grant-target", "The grant names no usable agent or task", "A grant names an active agent, or a task the connection's owner owns whose agent, if any, is active.")
	case errors.Is(err, application.ErrSchemaUnavailable):
		return newProblem(http.StatusServiceUnavailable, "not-migrated", "Not available until the database is migrated", "")
	case errors.Is(err, application.ErrInvalidCommand), errors.Is(err, lifecycle.ErrInvalid), errors.Is(err, identity.ErrInvalid):
		return newProblem(http.StatusUnprocessableEntity, "invalid-command", "Invalid command", "")
	}
	return newProblem(http.StatusInternalServerError, "internal", "Internal error", "")
}

func newProblem(status int, kind, title, detail string) Problem {
	return Problem{Type: "https://dac-plane.dev/problems/" + kind, Title: title, Status: status, Detail: detail}
}

func (a *API) problem(w http.ResponseWriter, r *http.Request, err error) {
	problem := problemFor(err)
	if problem.Status == http.StatusInternalServerError {
		a.logger.ErrorContext(r.Context(), "request failed", "method", r.Method, "path", r.URL.Path, "error", err)
	}
	if problem.Status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", `Bearer`)
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(problem.Status)
	_ = json.NewEncoder(w).Encode(problem)
}

// formatCursor renders an opaque cursor: generation, position and the tag of
// the stream it belongs to. parseCursor is its inverse.
func formatCursor(c application.EventCursor) string {
	return fmt.Sprintf("%d.%d.%s", c.Generation, c.Position, c.Stream)
}

func parseCursor(text string) (application.EventCursor, error) {
	parts := strings.Split(text, ".")
	invalid := fmt.Errorf("%w: malformed cursor", application.ErrInvalidCommand)
	if len(parts) != 3 || len(parts[2]) != 12 || strings.Trim(parts[2], "0123456789abcdef") != "" {
		return application.EventCursor{}, invalid
	}
	g, gErr := strconv.ParseUint(parts[0], 10, 64)
	p, pErr := strconv.ParseInt(parts[1], 10, 64)
	if gErr != nil || pErr != nil || g == 0 || g > math.MaxInt64 || p < 0 || strconv.FormatUint(g, 10) != parts[0] || strconv.FormatInt(p, 10) != parts[1] {
		return application.EventCursor{}, invalid
	}
	return application.EventCursor{Generation: g, Position: p, Stream: parts[2]}, nil
}
