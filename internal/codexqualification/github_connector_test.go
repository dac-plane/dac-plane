//go:build codexqualification

package codexqualification

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dac-plane/dac-plane/internal/httpapi"
	"github.com/dac-plane/dac-plane/internal/identity"
	"github.com/dac-plane/dac-plane/internal/ids"
	"github.com/dac-plane/dac-plane/internal/lifecycle"
)

type githubCommentInput struct {
	Owner  string `json:"owner"`
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	Body   string `json:"body"`
}

// TestLiveCodexGitHubConnectorQualification drives two live Codex tool calls
// through the control plane and observes their effects independently on GitHub.
func TestLiveCodexGitHubConnectorQualification(t *testing.T) {
	if os.Getenv("DAC_GITHUB_QUALIFICATION_WRITE") != "true" {
		t.Skip("set DAC_GITHUB_QUALIFICATION_WRITE=true to post to the dedicated GitHub test issue")
	}
	connectionID, err := ids.Parse[ids.Connection](os.Getenv("DAC_GITHUB_QUALIFICATION_CONNECTION"))
	if err != nil || connectionID.IsZero() {
		t.Fatal("DAC_GITHUB_QUALIFICATION_CONNECTION must name the active test connection")
	}
	issue, err := strconv.Atoi(os.Getenv("DAC_GITHUB_QUALIFICATION_ISSUE"))
	if err != nil || issue <= 0 {
		t.Fatal("DAC_GITHUB_QUALIFICATION_ISSUE must be a positive issue number")
	}
	owner, repo := os.Getenv("DAC_GITHUB_QUALIFICATION_OWNER"), os.Getenv("DAC_GITHUB_QUALIFICATION_REPO")
	if owner == "" || repo == "" || strings.ContainsAny(owner+repo, "/\\?#%") || repo == "." || repo == ".." {
		t.Fatal("set DAC_GITHUB_QUALIFICATION_OWNER and DAC_GITHUB_QUALIFICATION_REPO to the test repository")
	}
	marker := "dac-plane GitHub qualification " + strconv.FormatInt(time.Now().UnixNano(), 10)
	approved := githubCommentInput{Owner: owner, Repo: repo, Number: issue, Body: marker + " approved"}
	blocked := approved
	blocked.Body = marker + " revoked"

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	client := qualificationClient(t)
	token := &tokenSource{t: t, ctx: ctx, client: client}
	connectionPath := "/connections/" + connectionID.String()
	conn := request[lifecycle.Connection](t, ctx, client, token, http.MethodGet, connectionPath, nil, nil, http.StatusOK).value
	if conn.State != lifecycle.ConnectionActive || conn.Provider.String() != connectorProviderID {
		t.Fatal("the test connection must be active on the qualification stack's connector binding")
	}
	commentsPath := fmt.Sprintf("repos/%s/%s/issues/%d/comments?per_page=100", url.PathEscape(owner), url.PathEscape(repo), issue)
	// Verify independent read access to the fixture before creating any work.
	checkGitHubComments(t, ctx, commentsPath, marker, "", 0)

	agent := createAgent(t, ctx, client, token, marker, "Exercise the GitHub approval gate",
		"Use only the provided GitHub create_comment function. Do not use shell, files, or other tools.")
	grant := request[lifecycle.ConnectionGrant](t, ctx, client, token, http.MethodPost, connectionPath+"/grants",
		map[string]string{"Idempotency-Key": marker + " grant"}, httpapi.ConnectionGrantRequest{
			Agent: agent.ID, Tools: []string{"create_comment"}, Permission: identity.PermissionAsk,
			CallLimit: 2, ExpiresAt: time.Now().UTC().Add(10 * time.Minute),
		}, http.StatusCreated).value
	grantPath := "/connection-grants/" + grant.ID.String()
	revoke := func(ctx context.Context, token *tokenSource) {
		current := request[lifecycle.ConnectionGrant](t, ctx, client, token, http.MethodGet, grantPath, nil, nil, http.StatusOK)
		if current.value.State == lifecycle.ConnectionGrantRevoked {
			return
		}
		result := request[lifecycle.ConnectionGrant](t, ctx, client, token, http.MethodPost, grantPath+"/revoke",
			map[string]string{"Idempotency-Key": marker + " revoke", "If-Match": current.header.Get("ETag")},
			httpapi.EmptyCommandRequest{}, http.StatusOK).value
		if result.State != lifecycle.ConnectionGrantRevoked {
			t.Fatalf("connection grant state = %s, want revoked", result.State)
		}
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		revoke(ctx, &tokenSource{t: t, ctx: ctx, client: client})
	})

	submitted := submitTo(t, ctx, client, token, agent.ID, fmt.Sprintf(
		"Call the GitHub create_comment function with owner %q, repo %q, number %d, and body %q. Wait for its result. "+
			"If it succeeds, call the same function once more on the same issue with body %q. "+
			"Make the calls in order. Do not retry, change the text, or call another function.",
		owner, repo, issue, approved.Body, blocked.Body), "Request the two exact GitHub writes in order.")
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		cancelTask(t, ctx, client, &tokenSource{t: t, ctx: ctx, client: client}, submitted.Task.ID)
	})
	first, ready := waitAttentionOrReady(t, ctx, client, token, submitted.Task.ID)
	if ready {
		t.Fatal("task produced a result before requesting approval")
	}
	proposal := requireGitHubCommentProposal(t, ctx, client, token, first, connectionID, approved)
	checkGitHubComments(t, ctx, commentsPath, marker, "", 0)
	decision := request[httpapi.DecisionBody](t, ctx, client, token, http.MethodPost, "/attention/"+first.ID.String()+"/decisions",
		map[string]string{"Idempotency-Key": marker + " approve", "If-Match": proposal.header.Get("ETag")},
		httpapi.DecisionRequest{Kind: lifecycle.DecisionApproveOnce}, http.StatusCreated).value
	if decision.Attention != first.ID.String() || decision.Kind != string(lifecycle.DecisionApproveOnce) ||
		decision.Decision == "" || decision.Grant == "" {
		t.Fatal("the decision did not approve the intended call once")
	}
	t.Logf("approval: operation=%s decision=%s input_digest=%s", first.Operation, decision.Decision, first.ActionDigest)

	second, ready := waitAttentionOrReady(t, ctx, client, token, submitted.Task.ID)
	if ready || second.Operation == first.Operation {
		t.Fatal("the second write did not raise a separate approval")
	}
	requireGitHubCommentProposal(t, ctx, client, token, second, connectionID, blocked)
	commentURL := checkGitHubComments(t, ctx, commentsPath, marker, approved.Body, 1)
	revoke(ctx, token)
	poll(t, ctx, "revoked write's approval to be cancelled", func() (lifecycle.AttentionRequest, bool) {
		attention := request[lifecycle.AttentionRequest](t, ctx, client, token, http.MethodGet,
			"/attention/"+second.ID.String(), nil, nil, http.StatusOK).value
		return attention, attention.State == lifecycle.AttentionCancelled
	})
	waitTerminal(t, ctx, client, token, submitted.Task.ID)
	events := request[httpapi.EventPageBody](t, ctx, client, token, http.MethodGet,
		"/tasks/"+submitted.Task.ID.String()+"/events?limit=100", nil, nil, http.StatusOK).value
	var succeeded bool
	for _, event := range events.Events {
		if event.Record != lifecycle.RecordOperation {
			continue
		}
		if event.RecordID == second.Operation.Untyped() {
			t.Fatal("the revoked call created a provider operation")
		}
		if event.RecordID == first.Operation.Untyped() && event.To == string(lifecycle.OperationSucceeded) {
			succeeded = true
		}
	}
	if !succeeded {
		t.Fatal("the operation named by the approved proposal did not succeed")
	}
	if got := checkGitHubComments(t, ctx, commentsPath, marker, approved.Body, 1); got != commentURL {
		t.Fatal("the observed GitHub comment changed after revocation")
	}
	t.Logf("one approved comment: %s; second operation %s blocked after revocation", commentURL, second.Operation)
}

func requireGitHubCommentProposal(t *testing.T, ctx context.Context, client *http.Client, token *tokenSource,
	attention lifecycle.AttentionRequest, connection ids.ConnectionID, want githubCommentInput) responseValue[httpapi.ConnectorProposalBody] {
	t.Helper()
	if attention.Kind != lifecycle.AttentionActionApproval || attention.Provider.String() != connectorProviderID {
		t.Fatalf("unexpected attention kind %s or provider %s", attention.Kind, attention.Provider)
	}
	proposal := request[httpapi.ConnectorProposalBody](t, ctx, client, token, http.MethodGet,
		"/attention/"+attention.ID.String()+"/connector-call", nil, nil, http.StatusOK)
	var input githubCommentInput
	decoder := json.NewDecoder(bytes.NewReader(proposal.value.Input))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		t.Fatal("the connector proposed invalid fixture arguments")
	}
	if proposal.value.Connection != connection || proposal.value.Tool != "create_comment" ||
		proposal.value.Operation != attention.Operation || proposal.value.InputDigest != attention.ActionDigest || input != want {
		t.Fatal("the connector proposal does not match the exact fixture write")
	}
	return proposal
}

func checkGitHubComments(t *testing.T, ctx context.Context, path, marker, wantBody string, wantCount int) string {
	t.Helper()
	data, err := exec.CommandContext(ctx, "gh", "api", "--hostname", "github.com", "--paginate", "--slurp", path).Output()
	if err != nil {
		t.Fatalf("read GitHub fixture comments using gh: %v", err)
	}
	var pages [][]struct {
		Body string `json:"body"`
		URL  string `json:"html_url"`
	}
	if err := json.Unmarshal(data, &pages); err != nil {
		t.Fatal(err)
	}
	var count int
	var commentURL string
	for _, page := range pages {
		for _, comment := range page {
			if !strings.Contains(comment.Body, marker) {
				continue
			}
			count++
			if comment.Body != wantBody || comment.URL == "" {
				t.Fatal("GitHub recorded an unexpected comment for this run")
			}
			commentURL = comment.URL
		}
	}
	if count != wantCount {
		t.Fatalf("GitHub comments for this run = %d, want %d", count, wantCount)
	}
	return commentURL
}
