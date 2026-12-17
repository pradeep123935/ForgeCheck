package main

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
)

type Issue struct {
	Number int            `json:"number"`
	Title  string         `json:"title"`
	Body   string         `json:"body"`
	State  string         `json:"state"`
	Pull   map[string]any `json:"pull_request"`
}

type Comment struct {
	ID   int64  `json:"id"`
	Body string `json:"body"`
}

type Asset struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Size        *int64 `json:"size"`
	DownloadURL string `json:"browser_download_url"`
}

type Release struct {
	ID     int64   `json:"id"`
	Tag    string  `json:"tag_name"`
	Draft  bool    `json:"draft"`
	Assets []Asset `json:"assets"`
}

type repository interface {
	name() string
	refs(context.Context) (map[string]string, error)
	issues(context.Context) ([]Issue, error)
	comments(context.Context, int) ([]Comment, error)
	releases(context.Context) ([]Release, error)
	assets(context.Context, Release) ([]Asset, error)
	digest(context.Context, Asset) (string, error)
}

type Finding struct {
	Status string `json:"status"`
	Kind   string `json:"kind"`
	Item   string `json:"item"`
	Detail string `json:"detail"`
}

type Report struct {
	Source     string    `json:"source"`
	Target     string    `json:"target"`
	Demo       bool      `json:"demo,omitempty"`
	Complete   bool      `json:"complete"`
	AssetCheck string    `json:"asset_check"`
	Findings   []Finding `json:"findings"`
}

func (r *Report) add(status, kind, item, detail string) {
	if status == "unverified" {
		r.Complete = false
	}
	r.Findings = append(r.Findings, Finding{status, kind, item, detail})
}

func sides[T any](r *Report, kind, item string, source, target func() (T, error)) (T, T, bool) {
	a, errA := source()
	b, errB := target()
	if errA != nil {
		r.add("unverified", kind, item, "GitHub: "+errA.Error())
	}
	if errB != nil {
		r.add("unverified", kind, item, "Forgejo: "+errB.Error())
	}
	return a, b, errA == nil && errB == nil
}

func audit(ctx context.Context, source, target repository, hashAssets bool) Report {
	r := Report{Source: source.name(), Target: target.name(), Complete: true, AssetCheck: "name and size", Findings: []Finding{}}
	if hashAssets {
		r.AssetCheck = "name and SHA-256"
	}
	a, b, ok := sides(&r, "git", "branches and tags", func() (map[string]string, error) { return source.refs(ctx) }, func() (map[string]string, error) { return target.refs(ctx) })
	if ok {
		for ref, sha := range a {
			other, exists := b[ref]
			switch {
			case !exists:
				r.add("missing", "ref", ref, "absent from Forgejo")
			case sha != other:
				r.add("changed", "ref", ref, fmt.Sprintf("GitHub %s, Forgejo %s", sha, other))
			}
		}
	}
	compareIssues(ctx, &r, source, target)
	compareReleases(ctx, &r, source, target, hashAssets)
	sort.Slice(r.Findings, func(i, j int) bool {
		a, b := r.Findings[i], r.Findings[j]
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Item != b.Item {
			return a.Item < b.Item
		}
		if a.Status != b.Status {
			return a.Status < b.Status
		}
		return a.Detail < b.Detail
	})
	return r
}

func normalize(body string) string {
	return strings.TrimSpace(strings.ReplaceAll(body, "\r\n", "\n"))
}

type issueKey struct{ title, body string }

func keyFor(issue Issue) issueKey { return issueKey{normalize(issue.Title), normalize(issue.Body)} }

func compareIssues(ctx context.Context, r *Report, source, target repository) {
	a, b, ok := sides(r, "issues", "issue inventory", func() ([]Issue, error) { return source.issues(ctx) }, func() ([]Issue, error) { return target.issues(ctx) })
	if !ok {
		return
	}
	sourceCounts := map[issueKey]int{}
	targetIndex := map[issueKey][]Issue{}
	targetTitles := map[string]bool{}
	for _, issue := range a {
		sourceCounts[keyFor(issue)]++
	}
	for _, issue := range b {
		key := keyFor(issue)
		targetIndex[key] = append(targetIndex[key], issue)
		targetTitles[key.title] = true
	}
	for _, issue := range a {
		label := fmt.Sprintf("#%d %q", issue.Number, issue.Title)
		key := keyFor(issue)
		candidates := targetIndex[key]
		switch {
		case len(candidates) == 0 && targetTitles[key.title]:
			r.add("unverified", "issue", label, "same title exists, but no exact body match")
		case len(candidates) == 0:
			r.add("missing", "issue", label, "no matching title and body in Forgejo")
		case len(candidates) != 1 || sourceCounts[key] != 1:
			r.add("unverified", "issue", label, "duplicate title and body prevent a unique match")
		default:
			other := candidates[0]
			if issue.State != other.State {
				r.add("changed", "issue", label, fmt.Sprintf("GitHub state %s, Forgejo #%d state %s", issue.State, other.Number, other.State))
			}
			compareComments(ctx, r, label, source, target, issue.Number, other.Number)
		}
	}
}

func compareComments(ctx context.Context, r *Report, label string, source, target repository, sourceID, targetID int) {
	a, b, ok := sides(r, "comment", label, func() ([]Comment, error) { return source.comments(ctx, sourceID) }, func() ([]Comment, error) { return target.comments(ctx, targetID) })
	if !ok {
		return
	}
	counts := map[string]int{}
	for _, comment := range b {
		counts[normalize(comment.Body)]++
	}
	for _, comment := range a {
		body := normalize(comment.Body)
		if counts[body] == 0 {
			r.add("missing", "comment", label, fmt.Sprintf("GitHub comment %d has no body match on Forgejo #%d", comment.ID, targetID))
			continue
		}
		counts[body]--
	}
}

func compareReleases(ctx context.Context, r *Report, source, target repository, hashAssets bool) {
	a, b, ok := sides(r, "release", "release inventory", func() ([]Release, error) { return source.releases(ctx) }, func() ([]Release, error) { return target.releases(ctx) })
	if !ok {
		return
	}
	targetIndex := map[string][]Release{}
	for _, release := range b {
		if !release.Draft {
			targetIndex[release.Tag] = append(targetIndex[release.Tag], release)
		}
	}
	for _, release := range a {
		if release.Draft {
			continue
		}
		matches := targetIndex[release.Tag]
		switch len(matches) {
		case 0:
			r.add("missing", "release", release.Tag, "no published release for this tag on Forgejo")
		case 1:
			compareAssets(ctx, r, source, target, release, matches[0], hashAssets)
		default:
			r.add("unverified", "release", release.Tag, "multiple destination releases share this tag")
		}
	}
}

func compareAssets(ctx context.Context, r *Report, source, target repository, a, b Release, hashAssets bool) {
	srcAssets, destAssets, ok := sides(r, "asset", a.Tag, func() ([]Asset, error) { return source.assets(ctx, a) }, func() ([]Asset, error) { return target.assets(ctx, b) })
	if !ok {
		return
	}
	targetIndex := map[string][]Asset{}
	sourceCounts := map[string]int{}
	for _, asset := range srcAssets {
		sourceCounts[asset.Name]++
	}
	for _, asset := range destAssets {
		targetIndex[asset.Name] = append(targetIndex[asset.Name], asset)
	}
	for _, asset := range srcAssets {
		label := a.Tag + "/" + asset.Name
		matches := targetIndex[asset.Name]
		switch {
		case len(matches) == 0:
			r.add("missing", "asset", label, "absent from the Forgejo release")
		case len(matches) > 1 || sourceCounts[asset.Name] > 1:
			r.add("unverified", "asset", label, "duplicate asset names prevent a unique match")
		case hashAssets:
			x, y, ok := sides(r, "asset", label, func() (string, error) { return source.digest(ctx, asset) }, func() (string, error) { return target.digest(ctx, matches[0]) })
			if ok && x != y {
				r.add("changed", "asset", label, "SHA-256 differs")
			}
		case asset.Size == nil || matches[0].Size == nil:
			r.add("unverified", "asset", label, "API did not supply the asset size")
		case *asset.Size != *matches[0].Size:
			r.add("changed", "asset", label, fmt.Sprintf("GitHub %d bytes, Forgejo %d bytes", *asset.Size, *matches[0].Size))
		}
	}
}

func printReport(w io.Writer, r Report) error {
	var text strings.Builder
	if r.Demo {
		fmt.Fprintln(&text, "ForgeCheck demo (synthetic repositories)")
	}
	fmt.Fprintf(&text, "%s -> %s\nAsset check: %s\n", r.Source, r.Target, r.AssetCheck)
	for _, f := range r.Findings {
		fmt.Fprintf(&text, "%s %s %q — %s\n", strings.ToUpper(f.Status), f.Kind, f.Item, f.Detail)
	}
	switch {
	case !r.Complete:
		fmt.Fprintln(&text, "Incomplete comparison. Review the unverified checks.")
	case len(r.Findings) == 0:
		fmt.Fprintln(&text, "No differences found in the checks performed.")
	default:
		fmt.Fprintf(&text, "%d difference(s) found.\n", len(r.Findings))
	}
	_, err := io.WriteString(w, text.String())
	return err
}
