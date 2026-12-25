// Package gh is a small read-only client for the parts of the GitHub REST API
// that riskgate needs.
package gh

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Ref identifies one pull request.
type Ref struct {
	Owner, Repo string
	Number      int
}

func (r Ref) String() string {
	return fmt.Sprintf("https://github.com/%s/%s/pull/%d", r.Owner, r.Repo, r.Number)
}

var refPattern = regexp.MustCompile(`^(?:https?://github\.com/)?([\w.-]+)/([\w.-]+)(?:/pull/|#)(\d+)(?:[/?#].*)?$`)

// ParseRef accepts a pull request URL or the short form owner/repo#123.
func ParseRef(s string) (Ref, error) {
	m := refPattern.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return Ref{}, fmt.Errorf("not a pull request: %q (want https://github.com/owner/repo/pull/123)", s)
	}
	n, err := strconv.Atoi(m[3])
	if err != nil {
		return Ref{}, fmt.Errorf("bad pull request number in %q: %w", s, err)
	}
	return Ref{Owner: m[1], Repo: m[2], Number: n}, nil
}

// PR is the pull request metadata riskgate uses.
type PR struct {
	Number   int        `json:"number"`
	Title    string     `json:"title"`
	Body     string     `json:"body"`
	MergedAt *time.Time `json:"merged_at"`
	User     struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"user"`
	Head struct {
		SHA string `json:"sha"`
	} `json:"head"`
}

// File is one changed file. Patch is empty for binary and very large files.
type File struct {
	Filename  string `json:"filename"`
	Status    string `json:"status"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	Patch     string `json:"patch"`
}

// Client talks to the GitHub API. Token may be empty for public repositories,
// but unauthenticated requests hit the rate limit quickly.
type Client struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
}

// New returns a client for api.github.com.
func New(token string) *Client {
	return &Client{
		BaseURL: "https://api.github.com",
		Token:   token,
		HTTP:    &http.Client{Timeout: 30 * time.Second},
	}
}

// StatusError is returned for any non-200 response.
type StatusError struct {
	Code int
	Path string
	Body string
}

func (e *StatusError) Error() string {
	msg := fmt.Sprintf("github: %s returned %d: %s", e.Path, e.Code, e.Body)
	if e.Code == http.StatusForbidden || e.Code == http.StatusTooManyRequests {
		msg += " (if this is the rate limit, set GITHUB_TOKEN)"
	}
	return msg
}

func (c *Client) get(ctx context.Context, path, accept string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "riskgate")
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("github: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 20<<20))
	if err != nil {
		return nil, fmt.Errorf("github: reading %s: %w", path, err)
	}
	if resp.StatusCode != http.StatusOK {
		snippet := strings.TrimSpace(string(body))
		if len(snippet) > 200 {
			snippet = snippet[:200]
		}
		return nil, &StatusError{Code: resp.StatusCode, Path: path, Body: snippet}
	}
	return body, nil
}

func (c *Client) getJSON(ctx context.Context, path string, out any) error {
	body, err := c.get(ctx, path, "application/vnd.github+json")
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("github: decoding %s: %w", path, err)
	}
	return nil
}

// PullRequest fetches metadata for one pull request.
func (c *Client) PullRequest(ctx context.Context, r Ref) (PR, error) {
	var pr PR
	err := c.getJSON(ctx, fmt.Sprintf("/repos/%s/%s/pulls/%d", r.Owner, r.Repo, r.Number), &pr)
	return pr, err
}

// Files lists every changed file. GitHub caps this at 3,000 files.
func (c *Client) Files(ctx context.Context, r Ref) ([]File, error) {
	const perPage = 100
	var all []File
	for page := 1; page <= 30; page++ {
		var batch []File
		path := fmt.Sprintf("/repos/%s/%s/pulls/%d/files?per_page=%d&page=%d", r.Owner, r.Repo, r.Number, perPage, page)
		if err := c.getJSON(ctx, path, &batch); err != nil {
			return nil, err
		}
		all = append(all, batch...)
		if len(batch) < perPage {
			break
		}
	}
	return all, nil
}

// Content returns a file's bytes at a commit.
func (c *Client) Content(ctx context.Context, r Ref, file, sha string) ([]byte, error) {
	parts := strings.Split(file, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	path := fmt.Sprintf("/repos/%s/%s/contents/%s?ref=%s", r.Owner, r.Repo, strings.Join(parts, "/"), url.QueryEscape(sha))
	return c.get(ctx, path, "application/vnd.github.raw+json")
}

// MergedReverts returns up to 100 recent merged PRs with "Revert" in the title.
func (c *Client) MergedReverts(ctx context.Context, owner, repo string) ([]PR, error) {
	return c.search(ctx, fmt.Sprintf("repo:%s/%s is:pr is:merged Revert in:title", owner, repo), 1)
}

// MergedFixes returns one page of up to 100 PRs with "fix" in the title, newest
// first, merged on or after since (YYYY-MM-DD).
func (c *Client) MergedFixes(ctx context.Context, owner, repo, since string, page int) ([]PR, error) {
	return c.search(ctx, fmt.Sprintf("repo:%s/%s is:pr is:merged merged:>=%s fix in:title", owner, repo, since), page)
}

func (c *Client) search(ctx context.Context, query string, page int) ([]PR, error) {
	var out struct {
		Items []PR `json:"items"`
	}
	path := fmt.Sprintf("/search/issues?per_page=100&page=%d&sort=created&order=desc&q=%s", page, url.QueryEscape(query))
	err := c.getJSON(ctx, path, &out)
	return out.Items, err
}
