package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func findingOf(report Report, kind, status string) (Finding, bool) {
	for _, f := range report.Findings {
		if f.Kind == kind && f.Status == status {
			return f, true
		}
	}
	return Finding{}, false
}

func TestMarkdownRenumberedPull(t *testing.T) {
	var out, stderr bytes.Buffer
	code := run(context.Background(), []string{"demo", "--markdown"}, &out, &stderr)
	if code != 1 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	for _, want := range []string{"| missing | pr-comment |", "GitHub comment 502 has no body match on Forgejo #4",
		"[GitHub](https://github.com/example/atlas/pull/18#issuecomment-502)", "[Forgejo](https://codeberg.org/example/atlas/pulls/4)"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("report missing %q\n%s", want, out.String())
		}
	}
}

func TestPullStateAndExplicitMapping(t *testing.T) {
	source, target := demoRepos()
	target.pullList[0].Merged = false
	target.pullList[0].Body = "An importer rewrote this description."
	report := audit(context.Background(), source, target, auditOptions{Mapping: mappings{Pulls: map[int]int{18: 4}}})
	if finding, ok := findingOf(report, "pr", "changed"); !ok || finding.TargetURL != "https://codeberg.org/example/atlas/pulls/4" {
		t.Fatalf("missing mapped PR finding: %+v", report)
	}
	if _, ok := findingOf(report, "pr-comment", "missing"); !ok {
		t.Fatalf("missing mapped PR comment finding: %+v", report)
	}
	var sawState bool
	for _, f := range report.Findings {
		if f.Kind == "pr" && strings.Contains(f.Detail, "merged") && strings.Contains(f.Detail, "closed") {
			sawState = true
		}
	}
	if !sawState {
		t.Fatalf("missing merged-to-closed difference: %+v", report)
	}
}

func TestAmbiguousPullDoesNotClaimMissingComments(t *testing.T) {
	source, target := demoRepos()
	duplicate := target.pullList[0]
	duplicate.Number = 5
	target.pullList = append(target.pullList, duplicate)
	report := audit(context.Background(), source, target, auditOptions{})
	if report.Complete {
		t.Fatal("ambiguous pull produced a complete report")
	}
	if _, ok := findingOf(report, "pr-comment", "missing"); ok {
		t.Fatal("comments were compared on ambiguous PR")
	}
}

func TestGitHubPaginationAndRateRetry(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch attempts.Add(1) {
		case 1:
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
		case 2:
			w.Header().Set("Link", "<"+r.URL.Path+"?page=2>; rel=\"next\"")
			fmt.Fprint(w, `[{"number":1,"title":"One","state":"open"}]`)
		case 3:
			if r.URL.Query().Get("page") != "2" {
				t.Errorf("followed wrong link: %s", r.URL)
			}
			fmt.Fprint(w, `[{"number":2,"title":"Two","state":"closed","merged_at":"2026-12-17T10:00:00Z"}]`)
		default:
			t.Error("read beyond the final Link page")
			fmt.Fprint(w, `[]`)
		}
	}))
	defer server.Close()
	r, err := newRemote("https://github.com/example/atlas", true, "")
	if err != nil {
		t.Fatal(err)
	}
	r.api = server.URL + "/repos/example/atlas"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	pulls, err := r.pulls(ctx)
	if err != nil || len(pulls) != 2 || pulls[1].state() != "merged" {
		t.Fatalf("pulls %+v, error %v", pulls, err)
	}
}

func TestRateLimitBudgetAndCooldown(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()
	r, err := newRemote(server.URL+"/example/atlas", false, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/issues", "/pulls"} {
		_, err := r.get(context.Background(), server.URL+path, "application/json", false)
		if err == nil || !strings.Contains(err.Error(), "rate limit") || !strings.Contains(err.Error(), "retry after") {
			t.Fatalf("wrong rate error: %v", err)
		}
	}
	if attempts.Load() != 1 {
		t.Fatalf("made %d requests while cooling down", attempts.Load())
	}
}

func TestBaselineRoundTripKeepsEvidenceAndRedactsBodies(t *testing.T) {
	source, target := demoRepos()
	b, err := capture(context.Background(), source, true)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "baseline.json")
	if err := saveBaseline(path, b); err != nil {
		t.Fatal(err)
	}
	if err := saveBaseline(path, b); err == nil {
		t.Fatal("baseline was overwritten")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"Please keep the fallback", "Avoid the network", "Fix offline install", "browser_download_url\":\"https:"} {
		if strings.Contains(string(data), private) {
			t.Fatalf("baseline contains raw value %q", private)
		}
	}
	var decoded baseline
	if err := readJSON(path, &decoded); err != nil {
		t.Fatal(err)
	}
	if err := decoded.validate(); err != nil {
		t.Fatal(err)
	}
	report := audit(context.Background(), &decoded, target, auditOptions{HashAssets: decoded.HashAssets})
	if _, ok := findingOf(report, "pr-comment", "missing"); !ok {
		t.Fatalf("baseline lost PR evidence: %+v", report)
	}
	if _, ok := findingOf(report, "asset", "changed"); !ok {
		t.Fatalf("baseline lost asset digest: %+v", report)
	}
}

func TestMirrorDriftReverseAndAllowlist(t *testing.T) {
	source, target := demoRepos()
	target.gitRefs["refs/heads/production"] = "123"
	opts := auditOptions{RefsOnly: true, Reverse: true, Refs: []string{"refs/heads/production"}}
	report := audit(context.Background(), source, target, opts)
	if !report.Complete || len(report.Findings) != 1 || report.Findings[0].Item != "refs/heads/production" || !strings.Contains(report.Findings[0].Detail, "github.com") {
		t.Fatalf("unexpected drift report: %+v", report)
	}
	if report.Coverage["pr"].Scope != "out of scope" {
		t.Fatal("refs-only mode claims PR coverage")
	}
	opts.Refs = []string{"refs/heads/unknown"}
	report = audit(context.Background(), source, target, opts)
	if report.Complete {
		t.Fatal("unknown requested ref produced a clean report")
	}
}

func TestBatchWithInvalidEntriesReturnsEachResult(t *testing.T) {
	var stdout, stderr bytes.Buffer
	path := filepath.Join(t.TempDir(), "batch.json")
	config := `{"repositories":[{"source":"bad","target":"bad"},{"source":"https://github.com/example/project","target":"bad"}]}`
	if err := os.WriteFile(path, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	if code := run(context.Background(), []string{"batch", "--refs-only", "--json", path}, &stdout, &stderr); code != 2 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	var result []Report
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil || len(result) != 2 || result[0].Complete || result[1].Complete {
		t.Fatalf("batch result %s (%v)", stdout.String(), err)
	}
}

func TestLFSScansGitTreeAndDeduplicatesPointers(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("Git required")
	}
	ctx := context.Background()
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		output, err := gitOutput(ctx, dir, nil, args...)
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(output))
	}
	git("init", "--quiet")
	oid := fmt.Sprintf("%x", sha256.Sum256([]byte("actual bytes")))
	pointer := fmt.Sprintf("version https://git-lfs.github.com/spec/v1\noid sha256:%s\nsize 12\n", oid)
	for _, name := range []string{"asset one.bin", "asset two.bin"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(pointer), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git("add", "--", "asset one.bin", "asset two.bin")
	tree := git("write-tree")
	objects, err := scanLFSTree(ctx, dir, tree)
	if err != nil || len(objects) != 1 || objects[0].OID != oid || objects[0].Size != 12 {
		t.Fatalf("objects %+v, error %v", objects, err)
	}
}

func TestLFSBatchMissingAndHash(t *testing.T) {
	t.Setenv("FORGEJO_LFS_USER", "")
	oid := fmt.Sprintf("%x", sha256.Sum256([]byte("good")))
	lost := strings.Repeat("1", 64)
	var wrong atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/test/atlas.git/info/lfs/objects/batch":
			var req struct {
				Operation string
				Objects   []lfsObject
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || r.Method != "POST" || req.Operation != "download" || len(req.Objects) != 2 {
				t.Errorf("unexpected LFS request: %s %+v (%v)", r.Method, req, err)
			}
			fmt.Fprintf(w, `{"objects":[{"oid":"%s","size":4,"actions":{"download":{"href":"http://%s/object"}}},{"oid":"%s","error":{"code":404}}]}`, oid, r.Host, lost)
		case "/object":
			if wrong.Load() {
				fmt.Fprint(w, "evil")
			} else {
				fmt.Fprint(w, "good")
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	r, err := newRemote(server.URL+"/test/atlas", false, "")
	if err != nil {
		t.Fatal(err)
	}
	group := []lfsObject{{OID: oid, Size: 4}, {OID: lost, Size: 6}}
	results, err := r.lfsCheck(context.Background(), group, true)
	if err != nil || results[oid].Status != "compared" || results[lost].Status != "missing" {
		t.Fatalf("LFS results: %+v, %v", results, err)
	}
	wrong.Store(true)
	results, err = r.lfsCheck(context.Background(), group, true)
	if err != nil || results[oid].Status != "changed" {
		t.Fatalf("LFS results: %+v, %v", results, err)
	}
}
