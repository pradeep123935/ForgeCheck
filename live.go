package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

type remote struct {
	repo   *url.URL
	api    string
	github bool
	token  string
	http   *http.Client
}

var pathComponent = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

func allowedURL(u *url.URL) bool {
	if u.Hostname() == "" || u.User != nil {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	ip := net.ParseIP(u.Hostname())
	return u.Scheme == "http" && (strings.EqualFold(u.Hostname(), "localhost") || ip != nil && ip.IsLoopback())
}

func newRemote(raw string, github bool, token string) (*remote, error) {
	u, err := url.Parse(raw)
	if err != nil || !allowedURL(u) || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, fmt.Errorf("use an HTTPS repository URL without credentials, query, or fragment (loopback HTTP is supported)")
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 2 {
		return nil, fmt.Errorf("URL must include owner/repository")
	}
	parts[len(parts)-1] = strings.TrimSuffix(parts[len(parts)-1], ".git")
	for _, part := range parts {
		if !pathComponent.MatchString(part) || part == "." || part == ".." {
			return nil, fmt.Errorf("invalid URL path component")
		}
	}
	u.Path, u.RawPath = "/"+strings.Join(parts, "/"), ""
	repoPath := "/repos/" + strings.Join(parts[len(parts)-2:], "/")
	api := u.Scheme + "://" + u.Host + "/" + strings.Join(parts[:len(parts)-2], "/")
	api = strings.TrimSuffix(api, "/") + "/api/v1" + repoPath
	if github {
		if u.Scheme != "https" || !strings.EqualFold(u.Host, "github.com") || len(parts) != 2 {
			return nil, fmt.Errorf("source must be https://github.com/OWNER/REPO")
		}
		api = "https://api.github.com" + repoPath
	}
	client := &http.Client{Timeout: 2 * time.Minute, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 || !allowedURL(req.URL) || via[0].URL.Scheme == "https" && req.URL.Scheme != "https" {
			return http.ErrUseLastResponse
		}
		if !sameOrigin(req.URL, via[0].URL) {
			req.Header.Del("Authorization")
		}
		return nil
	}}
	return &remote{repo: u, api: api, github: github, token: token, http: client}, nil
}

func sameOrigin(a, b *url.URL) bool {
	return a.Scheme == b.Scheme && strings.EqualFold(a.Host, b.Host)
}

func (r *remote) name() string { return r.repo.String() }

func (r *remote) refs(ctx context.Context) (map[string]string, error) {
	clone := *r.repo
	clone.Path += ".git"
	cmd := exec.CommandContext(ctx, "git", "ls-remote", "--refs", "--", clone.String(), "refs/heads/*", "refs/tags/*")
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=never")
	data, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if _, ok := err.(*exec.Error); ok {
			return nil, fmt.Errorf("Git is required on PATH")
		}
		return nil, fmt.Errorf("git ls-remote failed (%w); check repository access and Git credentials", err)
	}
	refs := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		sha, ref, ok := strings.Cut(strings.TrimSuffix(line, "\r"), "\t")
		decoded, err := hex.DecodeString(sha)
		if !ok || err != nil || (len(decoded) != 20 && len(decoded) != 32) ||
			(!strings.HasPrefix(ref, "refs/heads/") && !strings.HasPrefix(ref, "refs/tags/")) {
			return nil, fmt.Errorf("unexpected git ls-remote output")
		}
		refs[ref] = sha
	}
	return refs, nil
}

func (r *remote) get(ctx context.Context, endpoint, accept string, authorize bool) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("could not construct HTTP request")
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", "ForgeCheck/0.1")
	if authorize && r.token != "" {
		req.Header.Set("Authorization", "Bearer "+r.token)
	}
	res, err := r.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if wrapped, ok := err.(*url.Error); ok {
			err = wrapped.Err
		}
		return nil, fmt.Errorf("request failed: %w", err)
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		return nil, fmt.Errorf("HTTP %d", res.StatusCode)
	}
	return res, nil
}

func readArray[T any](ctx context.Context, r *remote, endpoint string) ([]T, error) {
	res, err := r.get(ctx, endpoint, "application/json", true)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var batch []T
	if err := json.NewDecoder(res.Body).Decode(&batch); err != nil || batch == nil {
		return nil, fmt.Errorf("expected a JSON array")
	}
	return batch, nil
}

func list[T any](ctx context.Context, r *remote, path, query string, identity func(T) int64) ([]T, error) {
	limitKey := "limit"
	if r.github {
		limitKey = "per_page"
	}
	var items []T
	seen := map[int64]bool{}
	for page := 1; page <= 10000; page++ {
		endpoint := fmt.Sprintf("%s%s?%s=50&page=%d%s", r.api, path, limitKey, page, query)
		batch, err := readArray[T](ctx, r, endpoint)
		if err != nil {
			return nil, fmt.Errorf("%s page %d: %w", path, page, err)
		}
		if len(batch) == 0 {
			return items, nil
		}
		for _, item := range batch {
			id := identity(item)
			if id <= 0 || seen[id] {
				return nil, fmt.Errorf("%s page %d: missing or repeated item ID", path, page)
			}
			seen[id] = true
		}
		items = append(items, batch...)
	}
	return nil, fmt.Errorf("%s exceeded the pagination limit", path)
}

func (r *remote) issues(ctx context.Context) ([]Issue, error) {
	query := "&state=all"
	if !r.github {
		query += "&type=issues"
	}
	items, err := list(ctx, r, "/issues", query, func(x Issue) int64 { return int64(x.Number) })
	if err != nil {
		return nil, err
	}
	filtered := items[:0]
	for _, item := range items {
		if item.Pull == nil {
			filtered = append(filtered, item)
		}
	}
	return filtered, nil
}

func (r *remote) comments(ctx context.Context, number int) ([]Comment, error) {
	path := fmt.Sprintf("/issues/%d/comments", number)
	if !r.github {
		// Forgejo returns the entire comment thread in one response.
		return readArray[Comment](ctx, r, r.api+path)
	}
	return list(ctx, r, path, "", func(x Comment) int64 { return x.ID })
}

func (r *remote) releases(ctx context.Context) ([]Release, error) {
	return list(ctx, r, "/releases", "", func(x Release) int64 { return x.ID })
}

func (r *remote) assets(ctx context.Context, release Release) ([]Asset, error) {
	path := fmt.Sprintf("/releases/%d/assets", release.ID)
	if !r.github {
		// Forgejo returns the entire attachment list in one response.
		return readArray[Asset](ctx, r, r.api+path)
	}
	return list(ctx, r, path, "", func(x Asset) int64 { return x.ID })
}

func (r *remote) digest(ctx context.Context, asset Asset) (string, error) {
	endpoint := fmt.Sprintf("%s/releases/assets/%d", r.api, asset.ID)
	authorize := true
	if !r.github {
		dest, err := url.Parse(asset.DownloadURL)
		if err != nil || !allowedURL(dest) || dest.Fragment != "" || r.repo.Scheme == "https" && dest.Scheme != "https" {
			return "", fmt.Errorf("invalid asset download URL")
		}
		endpoint, authorize = dest.String(), sameOrigin(dest, r.repo)
	}
	res, err := r.get(ctx, endpoint, "application/octet-stream", authorize)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if r.github && strings.Contains(res.Header.Get("Content-Type"), "application/json") && res.Request.URL.String() == endpoint && res.Header.Get("X-GitHub-Media-Type") != "" {
		return "", fmt.Errorf("GitHub returned API metadata instead of asset bytes")
	}
	hash := sha256.New()
	size, err := io.Copy(hash, res.Body)
	if err != nil {
		return "", fmt.Errorf("could not read asset: %w", err)
	}
	if asset.Size != nil && size != *asset.Size {
		return "", fmt.Errorf("download returned %d bytes, API advertised %d", size, *asset.Size)
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
