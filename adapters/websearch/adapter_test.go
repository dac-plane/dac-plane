package websearchadapter

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dac-plane/dac-plane/adapterkit"
	"github.com/dac-plane/dac-plane/adapterkit/conformance"
	"github.com/dac-plane/dac-plane/adapterkit/wire"
	"github.com/santhosh-tekuri/jsonschema/v6"
	bolt "go.etcd.io/bbolt"
)

const (
	tenant       = "01900000-0000-7000-8000-000000000001"
	provider     = "01900000-0000-7000-8000-000000000002"
	attempt      = "01900000-0000-7000-8000-000000000003"
	operation    = "01900000-0000-7000-8000-000000000004"
	connectionID = "01900000-0000-7000-8000-000000000005"
	delivery     = "01900000-0000-7000-8000-000000000006"
	other        = "01900000-0000-7000-8000-000000000007"
	confirmURL   = "https://connector.example/confirm"
)

// fakeSearcher counts the queries that left the adapter.
type fakeSearcher struct {
	queries []string
	answer  func(context.Context) ([]Result, error)
}

func (f *fakeSearcher) Search(ctx context.Context, query string) ([]Result, error) {
	f.queries = append(f.queries, query)
	if f.answer != nil {
		return f.answer(ctx)
	}
	return []Result{{Title: "Go <1.27>", URL: "https://go.dev/", Snippet: "The Go language"}}, nil
}

type fixture struct {
	*Adapter
	searcher *fakeSearcher
	path     string
}

func setup(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{searcher: &fakeSearcher{}, path: filepath.Join(t.TempDir(), "state.db")}
	f.open(t)
	t.Cleanup(func() { _ = f.cfg.Store.Close() })
	return f
}

func (f *fixture) open(t *testing.T) {
	t.Helper()
	store, err := OpenStore(f.path)
	if err != nil {
		t.Fatal(err)
	}
	f.Adapter, err = New(Config{Store: store, TenantID: tenant, ProviderID: provider, ConfirmURL: confirmURL, Searcher: f.searcher})
	if err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) restart(t *testing.T) {
	t.Helper()
	if err := f.cfg.Store.Close(); err != nil {
		t.Fatal(err)
	}
	f.open(t)
}

func request(method string, args any) wire.Request {
	r := wire.Request{Operation: operation, Delivery: delivery, Tenant: tenant, Role: wire.RoleConnector, Method: method, Demand: "person", Deadline: time.Now().UTC().Add(time.Minute)}
	if args != nil {
		r.Arguments, _ = json.Marshal(args)
	}
	if method == "call_tool" || method == "read_call" {
		r.Attempt = attempt
	}
	return r
}

func searchCall(input string, change func(*execution)) wire.Request {
	e := execution{Grant: delivery, Source: "standing_grant", ConnectionGrant: delivery, Connection: connectionID, Tool: toolName, Input: json.RawMessage(input)}
	e.Request.Tenant, e.Request.Attempt, e.Request.Provider, e.Request.Operation = tenant, attempt, provider, operation
	e.Request.Action, e.Request.InputDigest = "connector."+toolName, digest(e.Input)
	e.Request.Scope.Class, e.Request.Scope.Target = "subject", "connection:"+connectionID
	if change != nil {
		change(&e)
	}
	return request("call_tool", e)
}

func send(t *testing.T, a *Adapter, r wire.Request) wire.Reply {
	t.Helper()
	reply, err := a.Send(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	return reply
}

func ok(t *testing.T, a *Adapter, r wire.Request, schema string, out any) wire.Reply {
	t.Helper()
	reply := send(t, a, r)
	if reply.Outcome != wire.OutcomeOK {
		t.Fatalf("%s failed: %+v", r.Method, reply.Failure)
	}
	if schema != "" {
		conform(t, schema, reply.Result)
	}
	if out != nil {
		if err := json.Unmarshal(reply.Result, out); err != nil {
			t.Fatal(err)
		}
	}
	return reply
}

func wantFailure(t *testing.T, reply wire.Reply, durability, code string) {
	t.Helper()
	if reply.Outcome != wire.OutcomeFailed || string(reply.Durability) != durability || reply.Failure == nil || reply.Failure.Code != code {
		t.Fatalf("got %+v (failure %+v), want %s %s", reply, reply.Failure, durability, code)
	}
}

// conform checks a reply payload against the product's JSON Schema, so the
// adapter cannot drift from the contract dac-plane decodes.
func conform(t *testing.T, name string, raw []byte) {
	t.Helper()
	path, err := filepath.Abs(filepath.Join("..", "..", "contracts", "jsonschema", "adapter", name+".schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	compiler.AssertFormat()
	schema, err := compiler.Compile(path)
	if err != nil {
		t.Fatal(err)
	}
	instance, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if err := schema.Validate(instance); err != nil {
		t.Fatalf("%s does not conform: %v\n%s", name, err, raw)
	}
}

func (f *fixture) begin(t *testing.T) (state string) {
	t.Helper()
	var started struct {
		URL string `json:"authorization_url"`
	}
	ok(t, f.Adapter, request("begin_authorization", map[string]any{"connection_id": connectionID, "expires_at": time.Now().UTC().Add(time.Minute)}), "authorization-started", &started)
	parsed, err := url.Parse(started.URL)
	if err != nil || !strings.HasPrefix(started.URL, confirmURL+"?") {
		t.Fatalf("authorization URL %q: %v", started.URL, err)
	}
	return parsed.Query().Get("state")
}

func (f *fixture) browse(method, state string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	values := url.Values{"state": {state}}.Encode()
	if method == http.MethodGet {
		f.Confirm(w, httptest.NewRequest(method, confirmURL+"?"+values, nil))
		return w
	}
	r := httptest.NewRequest(method, confirmURL, strings.NewReader(values))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	f.Confirm(w, r)
	return w
}

func (f *fixture) complete(t *testing.T, confirmation string) string {
	t.Helper()
	var result struct{ Status string }
	ok(t, f.Adapter, request("complete_authorization", map[string]string{"connection_id": connectionID, "confirmation": confirmation}), "authorization-result", &result)
	return result.Status
}

func (f *fixture) authorize(t *testing.T) (confirmation string) {
	t.Helper()
	w := f.browse(http.MethodPost, f.begin(t))
	var confirmed struct{ Confirmation string }
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &confirmed) != nil {
		t.Fatalf("confirm = %d %s", w.Code, w.Body)
	}
	if status := f.complete(t, confirmed.Confirmation); status != "authorized" {
		t.Fatalf("complete = %s", status)
	}
	return confirmed.Confirmation
}

type output struct {
	Results []Result
	Error   string
}

func result(t *testing.T, reply wire.Reply) (callResult, output) {
	t.Helper()
	if reply.Outcome != wire.OutcomeOK {
		t.Fatalf("no result: %+v", reply.Failure)
	}
	conform(t, "connector-result", reply.Result)
	var r callResult
	var o output
	if err := errors.Join(json.Unmarshal(reply.Result, &r), json.Unmarshal(r.Output, &o)); err != nil {
		t.Fatal(err)
	}
	canonical, err := json.Marshal(r.Output)
	if err != nil || !bytes.Equal(canonical, r.Output) || r.Digest != digest(r.Output) {
		t.Fatalf("output is not canonical or does not match its digest: %s", r.Output)
	}
	return r, o
}

func TestCatalogueOffersOneReadOnlyTool(t *testing.T) {
	var got struct {
		Tools []struct {
			Name     string
			ReadOnly bool `json:"read_only"`
		}
	}
	ok(t, setup(t).Adapter, request("list_tools", nil), "tool-catalogue", &got)
	if len(got.Tools) != 1 || got.Tools[0].Name != "web_search" || !got.Tools[0].ReadOnly {
		t.Fatalf("catalogue = %+v", got)
	}
}

func TestConfirmationNeedsTheOwnersBrowserAndWorksOnce(t *testing.T) {
	f := setup(t)
	state := f.begin(t)
	for range 2 { // opening the page is not consent
		w := f.browse(http.MethodGet, state)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Allow web search") {
			t.Fatalf("page = %d", w.Code)
		}
		if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'none'") {
			t.Fatalf("the page can be framed: %q", csp)
		}
	}
	guess := strings.Repeat("a", 43)
	if status := f.complete(t, guess); status != "pending" {
		t.Fatalf("before consent = %s", status)
	}
	w := f.browse(http.MethodPost, state)
	var confirmed struct{ Confirmation string }
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &confirmed) != nil {
		t.Fatalf("confirm = %d", w.Code)
	}
	if again := f.browse(http.MethodPost, state); again.Code != http.StatusBadRequest {
		t.Fatalf("the link worked twice: %d", again.Code)
	}
	if status := f.complete(t, guess); status != "pending" {
		t.Fatalf("a guessed proof = %s", status)
	}
	f.restart(t)
	for range 2 { // a repeated completion gets the same answer
		if status := f.complete(t, confirmed.Confirmation); status != "authorized" {
			t.Fatalf("complete = %s", status)
		}
	}
}

func TestConfirmationExpiresAndANewLinkReplacesTheOld(t *testing.T) {
	f := setup(t)
	first := f.begin(t)
	second := f.begin(t)
	if w := f.browse(http.MethodPost, first); w.Code != http.StatusBadRequest {
		t.Fatalf("replaced link = %d", w.Code)
	}
	if err := f.cfg.Store.db.Update(func(tx *bolt.Tx) error {
		return put(tx, "consent:"+digest([]byte(second)), consent{Connection: connectionID, ExpiresAt: time.Now().Add(-time.Second)})
	}); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		if w := f.browse(method, second); w.Code != http.StatusBadRequest {
			t.Fatalf("expired link, %s = %d", method, w.Code)
		}
	}
	for _, expires := range []time.Time{time.Now().Add(-time.Second), time.Now().Add(time.Hour)} {
		wantFailure(t, send(t, f.Adapter, request("begin_authorization", map[string]any{"connection_id": connectionID, "expires_at": expires})), wire.DurabilityRejected, wire.FailureInvalidArguments)
	}
}

func TestConfirmationReturnsToTheSurfaceInTheFragment(t *testing.T) {
	f := setup(t)
	f.cfg.ReturnURL = "https://surface.example/connections"
	w := f.browse(http.MethodPost, f.begin(t))
	location, err := url.Parse(w.Header().Get("Location"))
	if err != nil || w.Code != http.StatusSeeOther || location.RawQuery != "" {
		t.Fatalf("redirect = %d %q", w.Code, w.Header().Get("Location"))
	}
	values, err := url.ParseQuery(location.Fragment)
	if err != nil || values.Get("connection_id") != connectionID || f.complete(t, values.Get("confirmation")) != "authorized" {
		t.Fatalf("fragment %q did not complete the connection", location.Fragment)
	}
}

func TestSearchIsSentOnceAndItsResultReplays(t *testing.T) {
	f := setup(t)
	f.authorize(t)
	call := searchCall(`{"query":"go release"}`, nil)
	first := send(t, f.Adapter, call)
	r, o := result(t, first)
	if r.IsError || len(o.Results) != 1 || o.Results[0].Title != "Go <1.27>" {
		t.Fatalf("result = %+v %+v", r, o)
	}
	f.restart(t)
	for _, again := range []wire.Request{call, request("read_call", nil)} {
		if replay := send(t, f.Adapter, again); !bytes.Equal(replay.Result, first.Result) {
			t.Fatalf("%s replayed %s, want %s", again.Method, replay.Result, first.Result)
		}
	}
	wantFailure(t, send(t, f.Adapter, searchCall(`{"query":"other"}`, nil)), wire.DurabilityRejected, wire.FailureStalePrecondition)
	foreign := request("read_call", nil)
	foreign.Attempt = other
	wantFailure(t, send(t, f.Adapter, foreign), wire.DurabilityUnknown, wire.FailureUnknownOperation)
	if len(f.searcher.queries) != 1 || f.searcher.queries[0] != "go release" {
		t.Fatalf("queries sent = %q", f.searcher.queries)
	}
}

func TestRefusesWhatTheExecutionDoesNotCover(t *testing.T) {
	f := setup(t)
	f.authorize(t)
	query := `{"query":"go"}`
	for name, call := range map[string]wire.Request{
		"another provider":      searchCall(query, func(e *execution) { e.Request.Provider = other }),
		"another tenant":        searchCall(query, func(e *execution) { e.Request.Tenant = other }),
		"another attempt":       searchCall(query, func(e *execution) { e.Request.Attempt = other }),
		"another operation":     searchCall(query, func(e *execution) { e.Request.Operation = other }),
		"another connection":    searchCall(query, func(e *execution) { e.Connection = other }),
		"another action":        searchCall(query, func(e *execution) { e.Request.Action = "connector.other" }),
		"changed input":         searchCall(query, func(e *execution) { e.Input = json.RawMessage(`{"query":"changed"}`) }),
		"approval, no decision": searchCall(query, func(e *execution) { e.Source = "one_time_approval" }),
		"blank query":           searchCall(`{"query":" "}`, nil),
		"long query":            searchCall(`{"query":"`+strings.Repeat("a", maxQuery+1)+`"}`, nil),
		"unknown input":         searchCall(`{"query":"go","url":"http://169.254.169.254/"}`, nil),
	} {
		t.Run(name, func(t *testing.T) {
			wantFailure(t, send(t, f.Adapter, call), wire.DurabilityRejected, wire.FailureInvalidArguments)
		})
	}
	foreign := request("list_tools", nil)
	foreign.Tenant = other
	wantFailure(t, send(t, f.Adapter, foreign), wire.DurabilityRejected, wire.FailureUnauthorized)
	if len(f.searcher.queries) != 0 {
		t.Fatalf("queries sent = %q", f.searcher.queries)
	}
}

func TestRemovedConnectionCannotSearchOrReturn(t *testing.T) {
	f := setup(t)
	confirmation := f.authorize(t)
	outstanding := f.begin(t)
	for range 2 {
		ok(t, f.Adapter, request("revoke_connection", map[string]string{"connection_id": connectionID}), "", nil)
	}
	if r, o := result(t, send(t, f.Adapter, searchCall(`{"query":"go"}`, nil))); !r.IsError || o.Error == "" {
		t.Fatalf("result = %+v", o)
	}
	if status := f.complete(t, confirmation); status != "failed" {
		t.Fatalf("complete after removal = %s", status)
	}
	if w := f.browse(http.MethodPost, outstanding); w.Code != http.StatusBadRequest {
		t.Fatalf("link after removal = %d", w.Code)
	}
	wantFailure(t, send(t, f.Adapter, request("begin_authorization", map[string]any{"connection_id": connectionID, "expires_at": time.Now().Add(time.Minute)})), wire.DurabilityRejected, wire.FailureUnauthorized)
	if len(f.searcher.queries) != 0 {
		t.Fatalf("queries sent = %q", f.searcher.queries)
	}
}

func TestCancelledSearchIsNeverSentOrStops(t *testing.T) {
	cancel := wire.Cancel{Operation: operation, Delivery: delivery}
	t.Run("before it arrives", func(t *testing.T) {
		f := setup(t)
		f.authorize(t)
		if err := f.Cancel(context.Background(), cancel); err != nil {
			t.Fatal(err)
		}
		f.restart(t)
		if r, _ := result(t, send(t, f.Adapter, searchCall(`{"query":"go"}`, nil))); !r.IsError || len(f.searcher.queries) != 0 {
			t.Fatalf("result = %+v, queries = %q", r, f.searcher.queries)
		}
	})
	t.Run("while it runs", func(t *testing.T) {
		f := setup(t)
		f.authorize(t)
		f.searcher.answer = func(ctx context.Context) ([]Result, error) {
			wantFailure(t, send(t, f.Adapter, request("read_call", nil)), wire.DurabilityUnknown, wire.FailureResourceBusy)
			if err := f.Cancel(context.Background(), cancel); err != nil {
				t.Error(err)
			}
			<-ctx.Done()
			return nil, ctx.Err()
		}
		if r, o := result(t, send(t, f.Adapter, searchCall(`{"query":"go"}`, nil))); !r.IsError || !strings.Contains(o.Error, "cancelled") {
			t.Fatalf("result = %+v", o)
		}
	})
}

func TestInterruptedSearchIsSettledNotRepeated(t *testing.T) {
	f := setup(t)
	f.authorize(t)
	call := searchCall(`{"query":"go"}`, nil)
	// The record a process leaves when it dies after sending the query.
	if err := f.cfg.Store.db.Update(func(tx *bolt.Tx) error {
		return put(tx, callKey(operation), callRecord{Arguments: digest(call.Arguments), Attempt: attempt})
	}); err != nil {
		t.Fatal(err)
	}
	f.restart(t)
	first := send(t, f.Adapter, request("read_call", nil))
	if r, o := result(t, first); !r.IsError || !strings.Contains(o.Error, "interrupted") {
		t.Fatalf("result = %+v", o)
	}
	if again := send(t, f.Adapter, call); !bytes.Equal(again.Result, first.Result) || len(f.searcher.queries) != 0 {
		t.Fatalf("redelivery = %s, queries = %q", again.Result, f.searcher.queries)
	}
}

func TestResultsAreBounded(t *testing.T) {
	f := setup(t)
	f.authorize(t)
	f.searcher.answer = func(context.Context) ([]Result, error) {
		results := []Result{{Title: "script", URL: "javascript:alert(1)"}, {Title: "long", URL: "https://example.com/" + strings.Repeat("a", maxResultURL)}}
		for range 30 {
			// "<" takes six bytes once escaped, so ten of these exceed the limit.
			results = append(results, Result{Title: strings.Repeat("<", 2*maxTitle), URL: "https://example.com/", Snippet: strings.Repeat("<", 2*maxSnippet)})
		}
		return results, nil
	}
	r, o := result(t, send(t, f.Adapter, searchCall(`{"query":"go"}`, nil)))
	if len(r.Output) > maxOutput || len(o.Results) == 0 || len(o.Results) > maxResults {
		t.Fatalf("%d bytes, %d results", len(r.Output), len(o.Results))
	}
	for _, got := range o.Results {
		if got.URL != "https://example.com/" || len([]rune(got.Title)) != maxTitle || len([]rune(got.Snippet)) != maxSnippet {
			t.Fatalf("unbounded result for %q", got.URL)
		}
	}
}

func TestSearXNG(t *testing.T) {
	var redirected bool
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redirected = true }))
	defer elsewhere.Close()
	const secret = "provider detail"
	for name, test := range map[string]struct {
		status  int
		body    string
		want    int
		failure string
	}{
		"results":          {200, `{"query":"go","results":[{"title":"Go","url":"https://go.dev/","content":"The Go language","engine":"x","score":1}],"unresponsive_engines":[["y","timeout"]]}`, 1, ""},
		"no results":       {200, `{"results":[],"unresponsive_engines":[]}`, 0, ""},
		"no engine":        {200, `{"results":[],"unresponsive_engines":[["x","timeout"]]}`, 0, "some search engines did not answer"},
		"json not enabled": {403, secret, 0, "status 403"},
		"bang redirect":    {302, "", 0, "status 302"},
		"not JSON":         {200, "<html>" + secret, 0, "invalid response"},
		"provider is down": {0, "", 0, "unavailable"},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/root/search" || r.URL.RawQuery != "" {
					t.Errorf("request %s %s", r.Method, r.URL)
				}
				if r.PostFormValue("q") != "go & more" || r.PostFormValue("format") != "json" {
					t.Errorf("form = %v", r.PostForm)
				}
				w.Header().Set("Location", elsewhere.URL)
				w.WriteHeader(test.status)
				_, _ = io.WriteString(w, test.body)
			}))
			defer server.Close()
			if test.status == 0 {
				server.Close()
			}
			searcher, err := NewSearXNG(server.URL+"/root/", nil)
			if err != nil {
				t.Fatal(err)
			}
			results, err := searcher.Search(context.Background(), "go & more")
			if test.failure == "" {
				if err != nil || len(results) != test.want {
					t.Fatalf("got %v, %v", results, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.failure) || strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), server.URL) {
				t.Fatalf("error = %v, want %q and no provider detail", err, test.failure)
			}
		})
	}
	if redirected {
		t.Fatal("the query followed a redirect")
	}
}

func TestConfigurationNeedsSafeURLs(t *testing.T) {
	for _, raw := range []string{"", "http://search.example", "https://user:pass@search.example", "ftp://search.example", "https://search.example?x=1", "https://search.example?", "https://search.example#"} {
		if _, err := NewSearXNG(raw, nil); err == nil {
			t.Errorf("search URL %q accepted", raw)
		}
	}
	f := setup(t)
	for name, change := range map[string]func(*Config){
		"plain confirm URL": func(c *Config) { c.ConfirmURL = "http://connector.example/confirm" },
		"empty query":       func(c *Config) { c.ConfirmURL = confirmURL + "?" },
		"empty fragment":    func(c *Config) { c.ReturnURL = "https://surface.example/#" },
		"plain return URL":  func(c *Config) { c.ReturnURL = "http://surface.example" },
		"no searcher":       func(c *Config) { c.Searcher = nil },
		"bad tenant":        func(c *Config) { c.TenantID = "acme" },
	} {
		cfg := f.cfg
		change(&cfg)
		if _, err := New(cfg); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestConnectorConformanceOverThePublishedWire(t *testing.T) {
	f := setup(t)
	conformance.Run(t, conformance.Target{
		Fixture: conformance.Fixture{Provider: provider, Role: wire.RoleConnector, Request: request("list_tools", nil)},
		Start: func(ctx context.Context, endpoint conformance.Endpoint) (func(), error) {
			ctx, cancel := context.WithCancel(ctx)
			done := make(chan struct{})
			go func() {
				defer close(done)
				_ = adapterkit.Run(ctx, adapterkit.Config{URL: endpoint.URL, Provider: provider, Role: wire.RoleConnector, Handler: f.Adapter,
					Token: func(context.Context) (adapterkit.Token, error) {
						return adapterkit.Token{Value: "fixture", Expiry: time.Now().Add(time.Hour)}, nil
					},
					TLS:    &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: endpoint.RootCAs},
					Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), BackoffBase: 20 * time.Millisecond, BackoffMax: 100 * time.Millisecond})
			}()
			return func() { cancel(); <-done }, nil
		},
	})
}
