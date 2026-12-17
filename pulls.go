package main

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

type PullRef struct {
	Ref string `json:"ref"`
	SHA string `json:"sha"`
}

type Pull struct {
	Issue
	Head     PullRef `json:"head"`
	Base     PullRef `json:"base"`
	Merged   bool    `json:"merged"`
	MergedAt string  `json:"merged_at"`
}

func (p Pull) state() string {
	if p.Merged || p.MergedAt != "" {
		return "merged"
	}
	return p.State
}

func (r *remote) pulls(ctx context.Context) ([]Pull, error) {
	return list(ctx, r, "/pulls", "&state=all", func(p Pull) int64 { return int64(p.Number) })
}

type mappings struct {
	Issues map[int]int `json:"issues"`
	Pulls  map[int]int `json:"pulls"`
}

func validateMappings(m mappings) error {
	for _, group := range []map[int]int{m.Issues, m.Pulls} {
		seen := map[int]bool{}
		for a, b := range group {
			if a < 1 || b < 1 || seen[b] {
				return fmt.Errorf("mapping must use positive numbers and each destination at most once per kind")
			}
			seen[b] = true
		}
	}
	return nil
}

func recordURL(repo, kind string, number int) string {
	if number == 0 {
		return ""
	}
	path := "/issues/"
	if kind == "pr" {
		path = "/pulls/"
		parsed, err := url.Parse(repo)
		if err == nil && strings.EqualFold(parsed.Hostname(), "github.com") {
			path = "/pull/"
		}
	}
	return repo + path + strconv.Itoa(number)
}

type thread struct {
	issue Issue
	head  string
	base  string
	state string
}

func asIssues(issues []Issue) []thread {
	result := make([]thread, 0, len(issues))
	for _, i := range issues {
		result = append(result, thread{issue: i, state: i.State})
	}
	return result
}

func asPulls(pulls []Pull) []thread {
	result := make([]thread, 0, len(pulls))
	for _, p := range pulls {
		result = append(result, thread{issue: p.Issue, head: p.Head.SHA, base: p.Base.Ref, state: p.state()})
	}
	return result
}

// Match exact identities before inspecting mutable state or discussion. A
// GitHub number is never treated as an automatic identity on Forgejo.
func compareThreads(ctx context.Context, r *Report, source, target repository, kind string, a, b []thread, mapping map[int]int) {
	targetByNumber := map[int]thread{}
	targetByText := map[issueKey][]thread{}
	targetByTitle := map[string]bool{}
	sourceCounts := map[issueKey]int{}
	used := map[int]bool{}
	sourceNumbers := map[int]bool{}
	for _, i := range a {
		if _, mapped := mapping[i.issue.Number]; !mapped {
			sourceCounts[keyFor(i.issue)]++
		}
		sourceNumbers[i.issue.Number] = true
	}
	for x, y := range mapping {
		used[y] = true
		if !sourceNumbers[x] {
			r.evidence("unverified", kind, fmt.Sprintf("#%d", x), "mapped GitHub record is absent from the inventory", recordURL(r.Source, kind, x), recordURL(r.Target, kind, y))
		}
	}
	for _, i := range b {
		targetByNumber[i.issue.Number] = i
		key := keyFor(i.issue)
		targetByTitle[key.title] = true
		if !used[i.issue.Number] {
			targetByText[key] = append(targetByText[key], i)
		}
	}

	for _, item := range a {
		issue := item.issue
		sourceLink := recordURL(r.Source, kind, issue.Number)
		label := fmt.Sprintf("#%d", issue.Number)
		if issue.Title != "" {
			label += fmt.Sprintf(" %q", issue.Title)
		}
		key := keyFor(issue)
		var other thread
		if mapped, explicit := mapping[issue.Number]; explicit {
			var matched bool
			other, matched = targetByNumber[mapped]
			if !matched {
				r.evidence("missing", kind, label, "explicitly mapped Forgejo record is absent", sourceLink, recordURL(r.Target, kind, mapped))
				continue
			}
		} else {
			candidates := targetByText[key]
			switch {
			case len(candidates) == 0 && targetByTitle[key.title]:
				r.evidence("unverified", kind, label, "same title exists but no unassigned exact match; supply a number mapping", sourceLink, "")
				continue
			case len(candidates) == 0:
				r.evidence("missing", kind, label, "no matching title and body in Forgejo", sourceLink, "")
				continue
			case len(candidates) != 1 || sourceCounts[key] != 1:
				r.evidence("unverified", kind, label, "duplicate title and body prevent a unique match; supply a number mapping", sourceLink, "")
				continue
			default:
				other = candidates[0]
			}
		}

		targetLink := recordURL(r.Target, kind, other.issue.Number)
		if key != keyFor(other.issue) {
			r.evidence("changed", kind, label, "title or description differs on the explicitly mapped record", sourceLink, targetLink)
		}
		if !validState(item.state, kind) || !validState(other.state, kind) {
			r.evidence("unverified", kind, label, "API did not provide a recognized state", sourceLink, targetLink)
		} else if item.state != other.state {
			r.evidence("changed", kind, label, fmt.Sprintf("GitHub state %s, Forgejo #%d state %s", item.state, other.issue.Number, other.state), sourceLink, targetLink)
		}
		if kind == "pr" {
			if item.head != "" && other.head != "" && item.head != other.head {
				r.evidence("changed", kind, label, "head commit differs", sourceLink, targetLink)
			}
			if item.base != "" && other.base != "" && item.base != other.base {
				r.evidence("changed", kind, label, "base branch differs", sourceLink, targetLink)
			}
		}
		r.checked(kind, 1)
		commentKind := "comment"
		if kind == "pr" {
			commentKind = "pr-comment"
		}
		compareComments(ctx, r, label, source, target, issue.Number, other.issue.Number, commentKind, sourceLink, targetLink)
	}
}

func validState(state, kind string) bool {
	return state == "open" || state == "closed" || kind == "pr" && state == "merged"
}

func comparePulls(ctx context.Context, r *Report, source, target repository, mapping map[int]int) {
	a, b, ok := sides(r, "pr", "pull request inventory", func() ([]Pull, error) { return source.pulls(ctx) }, func() ([]Pull, error) { return target.pulls(ctx) })
	if ok {
		compareThreads(ctx, r, source, target, "pr", asPulls(a), asPulls(b), mapping)
	} else {
		r.add("unverified", "pr-comment", "PR discussion inventory", "pull request inventory is incomplete")
	}
}
