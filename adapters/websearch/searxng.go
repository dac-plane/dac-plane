package websearchadapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// maxResponse bounds a provider response before it is decoded.
const maxResponse = 4 << 20

type searxng struct {
	endpoint string
	client   http.Client
}

// NewSearXNG searches with a SearXNG instance's JSON API
// (https://docs.searxng.org/dev/search_api.html). The instance must enable
// the json format. base is its root URL.
func NewSearXNG(base string, transport http.RoundTripper) (Searcher, error) {
	if !safeURL(base) {
		return nil, errors.New("the search provider URL must use HTTPS, or HTTP on loopback, without credentials, query or fragment")
	}
	return &searxng{endpoint: trimSlash(base) + "/search", client: http.Client{
		Transport: transport,
		// The query goes to the configured instance only. SearXNG answers an
		// external bang ("!!g") with a redirect to another site.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func (s *searxng) Search(ctx context.Context, query string) ([]Result, error) {
	// POST keeps the query out of URLs and so out of access logs.
	form := url.Values{"q": {query}, "format": {"json"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, errors.New("the search request could not be prepared")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "dac-plane-websearch-connector")
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, errors.New("the search provider is unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the search provider refused the request with status %d", resp.StatusCode)
	}
	var body struct {
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
		} `json:"results"`
		Unresponsive []json.RawMessage `json:"unresponsive_engines"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponse)).Decode(&body); err != nil {
		return nil, errors.New("the search provider returned an invalid response")
	}
	// The response does not say whether any engine answered, so an empty result
	// with failed engines is not reported as an empty web.
	if len(body.Results) == 0 && len(body.Unresponsive) > 0 {
		return nil, errors.New("the search found no results, and some search engines did not answer")
	}
	results := make([]Result, 0, len(body.Results))
	for _, r := range body.Results {
		results = append(results, Result{Title: r.Title, URL: r.URL, Snippet: r.Content})
	}
	return results, nil
}
