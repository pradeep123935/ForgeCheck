package main

import (
	"context"
	"fmt"
	"maps"
	"time"
)

type baselineInfo struct {
	Version    int       `json:"version"`
	Source     string    `json:"source"`
	StartedAt  time.Time `json:"started_at"`
	CapturedAt time.Time `json:"captured_at"`
	HashAssets bool      `json:"hash_assets"`
}

type baseline struct {
	baselineInfo
	Refs         map[string]string `json:"refs"`
	Issues       []Issue           `json:"issues"`
	Pulls        []Pull            `json:"pulls"`
	Comments     map[int][]Comment `json:"comments"`
	Releases     []Release         `json:"releases"`
	AssetDigests map[int64]string  `json:"asset_digests,omitempty"`
}

func capture(ctx context.Context, source repository, hash bool) (*baseline, error) {
	b := &baseline{
		baselineInfo: baselineInfo{Version: 1, Source: source.name(), StartedAt: time.Now().UTC(), HashAssets: hash},
		Comments:     map[int][]Comment{}, AssetDigests: map[int64]string{},
	}
	var err error
	if b.Refs, err = source.refs(ctx); err != nil {
		return nil, fmt.Errorf("capture refs: %w", err)
	}
	if b.Issues, err = source.issues(ctx); err != nil {
		return nil, fmt.Errorf("capture issues: %w", err)
	}
	if b.Pulls, err = source.pulls(ctx); err != nil {
		return nil, fmt.Errorf("capture pull requests: %w", err)
	}
	if b.Releases, err = source.releases(ctx); err != nil {
		return nil, fmt.Errorf("capture releases: %w", err)
	}
	b.Issues = append([]Issue{}, b.Issues...)
	b.Pulls = append([]Pull{}, b.Pulls...)
	for i := range b.Issues {
		if err := b.captureThread(ctx, source, &b.Issues[i]); err != nil {
			return nil, err
		}
	}
	for i := range b.Pulls {
		if err := b.captureThread(ctx, source, &b.Pulls[i].Issue); err != nil {
			return nil, err
		}
	}
	published := make([]Release, 0, len(b.Releases))
	for _, release := range b.Releases {
		if release.Draft {
			continue
		}
		assets, err := source.assets(ctx, release)
		if err != nil {
			return nil, fmt.Errorf("capture release %s: %w", release.Tag, err)
		}
		for i, asset := range assets {
			if hash {
				sum, err := source.digest(ctx, asset)
				if err != nil {
					return nil, fmt.Errorf("capture asset %s/%s: %w", release.Tag, asset.Name, err)
				}
				b.AssetDigests[asset.ID] = sum
			}
			assets[i].DownloadURL = ""
		}
		release.Assets = assets
		published = append(published, release)
	}
	b.Releases = published
	finalRefs, err := source.refs(ctx)
	if err != nil {
		return nil, fmt.Errorf("recheck source refs: %w", err)
	}
	if !maps.Equal(b.Refs, finalRefs) {
		return nil, fmt.Errorf("source refs changed during capture; run the capture against a quiet repository")
	}
	b.CapturedAt = time.Now().UTC()
	return b, nil
}

func (b *baseline) captureThread(ctx context.Context, source repository, issue *Issue) error {
	comments, err := source.comments(ctx, issue.Number)
	if err != nil {
		return fmt.Errorf("capture discussion #%d: %w", issue.Number, err)
	}
	for i, comment := range comments {
		comments[i] = Comment{ID: comment.ID, BodyDigest: textDigest(comment.Body, comment.BodyDigest)}
	}
	b.Comments[issue.Number] = comments
	*issue = Issue{Number: issue.Number, State: issue.State, TitleDigest: textDigest(issue.Title, issue.TitleDigest), BodyDigest: textDigest(issue.Body, issue.BodyDigest)}
	return nil
}

func (b *baseline) validate() error {
	if b.Version != 1 || b.StartedAt.IsZero() || b.CapturedAt.IsZero() || b.CapturedAt.Before(b.StartedAt) || b.Refs == nil || b.Issues == nil || b.Pulls == nil || b.Comments == nil || b.Releases == nil {
		return fmt.Errorf("invalid or unsupported baseline")
	}
	if _, err := newRemote(b.Source, true, ""); err != nil {
		return fmt.Errorf("invalid baseline source: %w", err)
	}
	seen := map[int]bool{}
	threads := append(asIssues(b.Issues), asPulls(b.Pulls)...)
	for _, t := range threads {
		issue := t.issue
		comments, ok := b.Comments[issue.Number]
		if issue.Number < 1 || seen[issue.Number] || !ok || !validSHA256(issue.TitleDigest) || !validSHA256(issue.BodyDigest) || issue.Title != "" || issue.Body != "" {
			return fmt.Errorf("invalid or incomplete baseline discussion #%d", issue.Number)
		}
		seen[issue.Number] = true
		for _, c := range comments {
			if c.ID < 1 || c.Body != "" || !validSHA256(c.BodyDigest) {
				return fmt.Errorf("invalid baseline comment on #%d", issue.Number)
			}
		}
	}
	for _, release := range b.Releases {
		for _, asset := range release.Assets {
			if asset.DownloadURL != "" || b.HashAssets && !validSHA256(b.AssetDigests[asset.ID]) {
				return fmt.Errorf("invalid baseline release asset")
			}
		}
	}
	return nil
}

func (b *baseline) name() string                                    { return b.Source }
func (b *baseline) refs(context.Context) (map[string]string, error) { return b.Refs, nil }
func (b *baseline) issues(context.Context) ([]Issue, error)         { return b.Issues, nil }
func (b *baseline) pulls(context.Context) ([]Pull, error)           { return b.Pulls, nil }
func (b *baseline) comments(_ context.Context, n int) ([]Comment, error) {
	items, ok := b.Comments[n]
	if !ok {
		return nil, fmt.Errorf("discussion missing from baseline")
	}
	return items, nil
}
func (b *baseline) releases(context.Context) ([]Release, error) { return b.Releases, nil }
func (b *baseline) assets(_ context.Context, release Release) ([]Asset, error) {
	return release.Assets, nil
}
func (b *baseline) digest(_ context.Context, a Asset) (string, error) {
	sum, ok := b.AssetDigests[a.ID]
	if !ok {
		return "", fmt.Errorf("digest missing from baseline")
	}
	return sum, nil
}
