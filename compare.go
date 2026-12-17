package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"sort"
	"strings"
)

type Issue struct {
	Number      int            `json:"number"`
	Title       string         `json:"title"`
	Body        string         `json:"body"`
	State       string         `json:"state"`
	Pull        map[string]any `json:"pull_request"`
	TitleDigest string         `json:"title_digest,omitempty"`
	BodyDigest  string         `json:"body_digest,omitempty"`
}

type Comment struct {
	ID         int64  `json:"id"`
	Body       string `json:"body"`
	BodyDigest string `json:"body_digest,omitempty"`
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
	pulls(context.Context) ([]Pull, error)
	comments(context.Context, int) ([]Comment, error)
	releases(context.Context) ([]Release, error)
	assets(context.Context, Release) ([]Asset, error)
	digest(context.Context, Asset) (string, error)
}

type Finding struct {
	Status    string `json:"status"`
	Kind      string `json:"kind"`
	Item      string `json:"item"`
	Detail    string `json:"detail"`
	SourceURL string `json:"source_url,omitempty"`
	TargetURL string `json:"target_url,omitempty"`
}

type Report struct {
	Source     string              `json:"source"`
	Target     string              `json:"target"`
	Demo       bool                `json:"demo,omitempty"`
	Complete   bool                `json:"complete"`
	AssetCheck string              `json:"asset_check"`
	Findings   []Finding           `json:"findings"`
	Coverage   map[string]Coverage `json:"coverage"`
	Baseline   *baselineInfo       `json:"baseline,omitempty"`
}

type Coverage struct {
	Scope      string `json:"scope"`
	Compared   int    `json:"compared"`
	Missing    int    `json:"missing"`
	Changed    int    `json:"changed"`
	Unverified int    `json:"unverified"`
}

func (r *Report) add(status, kind, item, detail string) {
	r.evidence(status, kind, item, detail, "", "")
}

func (r *Report) evidence(status, kind, item, detail, sourceURL, targetURL string) {
	c := r.Coverage[kind]
	switch status {
	case "missing":
		c.Missing++
	case "changed":
		c.Changed++
	case "unverified":
		c.Unverified++
	}
	if status == "unverified" {
		r.Complete = false
	}
	r.Coverage[kind] = c
	r.Findings = append(r.Findings, Finding{status, kind, item, detail, sourceURL, targetURL})
}

func (r *Report) checked(kind string, n int) {
	c := r.Coverage[kind]
	c.Compared += n
	r.Coverage[kind] = c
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

type auditOptions struct {
	HashAssets bool
	RefsOnly   bool
	Reverse    bool
	Refs       []string
	Mapping    mappings
	LFS        lfsOptions
}

func newReport(source, target string) Report {
	return Report{Source: source, Target: target, Complete: true, AssetCheck: "name and size", Findings: []Finding{}, Coverage: map[string]Coverage{}}
}

func audit(ctx context.Context, source, target repository, options auditOptions) Report {
	r := newReport(source.name(), target.name())
	if options.HashAssets {
		r.AssetCheck = "name and SHA-256"
	}
	if options.RefsOnly {
		r.AssetCheck = "out of scope"
	}
	refScope := "all source branches and tags"
	if len(options.Refs) > 0 {
		refScope = strings.Join(options.Refs, ", ")
	}
	r.Coverage["ref"] = Coverage{Scope: refScope}
	left, right := source, target
	if options.Reverse {
		left, right = right, left
	}
	a, b, ok := sides(&r, "ref", "branches and tags", func() (map[string]string, error) { return source.refs(ctx) }, func() (map[string]string, error) { return target.refs(ctx) })
	if ok {
		if options.Reverse {
			a, b = b, a
		}
		wanted := map[string]bool{}
		for _, ref := range options.Refs {
			wanted[ref] = true
			if _, exists := a[ref]; !exists {
				r.add("unverified", "ref", ref, "requested ref is absent from "+left.name())
			}
		}
		for ref, sha := range a {
			if len(wanted) > 0 && !wanted[ref] {
				continue
			}
			other, exists := b[ref]
			switch {
			case !exists:
				r.add("missing", "ref", ref, "absent from "+right.name())
			case sha != other:
				r.add("changed", "ref", ref, fmt.Sprintf("%s %s, %s %s", left.name(), sha, right.name(), other))
			}
			if exists {
				r.checked("ref", 1)
			}
		}
	}
	for kind, scope := range map[string]string{
		"issue": "open and closed issues", "comment": "issue discussion bodies", "pr": "open, closed and merged pull requests",
		"pr-comment": "top-level pull request discussion bodies", "review": "review summaries and inline review anchors are out of scope",
		"release": "published releases", "asset": r.AssetCheck, "lfs": "out of scope",
	} {
		if options.RefsOnly {
			scope = "out of scope"
		}
		r.Coverage[kind] = Coverage{Scope: scope}
	}
	if !options.RefsOnly {
		compareIssues(ctx, &r, source, target, options.Mapping.Issues)
		comparePulls(ctx, &r, source, target, options.Mapping.Pulls)
		compareReleases(ctx, &r, source, target, options.HashAssets)
		if options.LFS.Mode != "" {
			compareLFS(ctx, &r, source, target, options.LFS)
		}
	}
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

func textDigest(text, captured string) string {
	if captured != "" {
		return captured
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(normalize(text))))
}

func keyFor(issue Issue) issueKey {
	return issueKey{textDigest(issue.Title, issue.TitleDigest), textDigest(issue.Body, issue.BodyDigest)}
}

func compareIssues(ctx context.Context, r *Report, source, target repository, mapping map[int]int) {
	a, b, ok := sides(r, "issue", "issue inventory", func() ([]Issue, error) { return source.issues(ctx) }, func() ([]Issue, error) { return target.issues(ctx) })
	if ok {
		compareThreads(ctx, r, source, target, "issue", asIssues(a), asIssues(b), mapping)
	} else {
		r.add("unverified", "comment", "issue discussion inventory", "issue inventory is incomplete")
	}
}

func compareComments(ctx context.Context, r *Report, label string, source, target repository, sourceID, targetID int, kind, sourceLink, targetLink string) {
	a, b, ok := sides(r, kind, label, func() ([]Comment, error) { return source.comments(ctx, sourceID) }, func() ([]Comment, error) { return target.comments(ctx, targetID) })
	if !ok {
		return
	}
	counts := map[string]int{}
	for _, comment := range b {
		counts[textDigest(comment.Body, comment.BodyDigest)]++
	}
	for _, comment := range a {
		body := textDigest(comment.Body, comment.BodyDigest)
		if counts[body] == 0 {
			link := sourceLink + fmt.Sprintf("#issuecomment-%d", comment.ID)
			r.evidence("missing", kind, label, fmt.Sprintf("GitHub comment %d has no body match on Forgejo #%d", comment.ID, targetID), link, targetLink)
			continue
		}
		counts[body]--
		r.checked(kind, 1)
	}
}

func compareReleases(ctx context.Context, r *Report, source, target repository, hashAssets bool) {
	a, b, ok := sides(r, "release", "release inventory", func() ([]Release, error) { return source.releases(ctx) }, func() ([]Release, error) { return target.releases(ctx) })
	if !ok {
		r.add("unverified", "asset", "release attachment inventory", "release inventory is incomplete")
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
			r.checked("release", 1)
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
			if ok {
				r.checked("asset", 1)
			}
		case asset.Size == nil || matches[0].Size == nil:
			r.add("unverified", "asset", label, "API did not supply the asset size")
		case *asset.Size != *matches[0].Size:
			r.checked("asset", 1)
			r.add("changed", "asset", label, fmt.Sprintf("GitHub %d bytes, Forgejo %d bytes", *asset.Size, *matches[0].Size))
		default:
			r.checked("asset", 1)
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
