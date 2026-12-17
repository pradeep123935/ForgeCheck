package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
)

type lfsOptions struct{ Mode, Ref string }
type lfsObject struct {
	OID  string `json:"oid"`
	Size int64  `json:"size"`
	Path string `json:"-"`
}
type lfsResult struct{ Status, Detail string }

type lfsSource interface {
	lfsPointers(context.Context, string) ([]lfsObject, error)
}
type lfsTarget interface {
	lfsCheck(context.Context, []lfsObject, bool) (map[string]lfsResult, error)
}

func validSHA256(s string) bool {
	if len(s) != 64 || s != strings.ToLower(s) {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func gitOutput(ctx context.Context, dir string, input []byte, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=never", "GIT_LFS_SKIP_SMUDGE=1")
	cmd.Stdin = bytes.NewReader(input)
	data, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return data, err
}

func (r *remote) lfsPointers(ctx context.Context, ref string) ([]lfsObject, error) {
	dir, err := os.MkdirTemp("", "forgecheck-lfs-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	if _, err := gitOutput(ctx, dir, nil, "init", "--bare", "--quiet"); err != nil {
		return nil, fmt.Errorf("initialize temporary Git repository: %w", err)
	}
	if ref != "HEAD" {
		if _, err := gitOutput(ctx, dir, nil, "check-ref-format", ref); err != nil {
			return nil, fmt.Errorf("invalid LFS ref %q", ref)
		}
	}
	if _, err := gitOutput(ctx, dir, nil, "fetch", "--quiet", "--depth=1", "--no-tags", "--", r.name()+".git", ref); err != nil {
		return nil, fmt.Errorf("fetch source ref %s for LFS scan: %w", ref, err)
	}
	return scanLFSTree(ctx, dir, "FETCH_HEAD")
}

func scanLFSTree(ctx context.Context, dir, ref string) ([]lfsObject, error) {
	tree, err := gitOutput(ctx, dir, nil, "ls-tree", "-rlz", ref)
	if err != nil {
		return nil, fmt.Errorf("list Git tree: %w", err)
	}
	paths := map[string]string{}
	var requests strings.Builder
	for _, line := range bytes.Split(tree, []byte{0}) {
		meta, path, ok := bytes.Cut(line, []byte{'\t'})
		fields := bytes.Fields(meta)
		if !ok || len(fields) != 4 || string(fields[1]) != "blob" || string(fields[0]) == "120000" {
			continue
		}
		size, err := strconv.ParseInt(string(fields[3]), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid Git blob size")
		}
		blob := string(fields[2])
		if size == 0 || size >= 1024 || paths[blob] != "" {
			continue
		}
		paths[blob] = string(path)
		fmt.Fprintln(&requests, blob)
	}
	data, err := gitOutput(ctx, dir, []byte(requests.String()), "cat-file", "--batch")
	if err != nil {
		return nil, fmt.Errorf("read candidate LFS pointers: %w", err)
	}
	objects := map[string]lfsObject{}
	for i := 0; i < len(paths); i++ {
		header, rest, ok := bytes.Cut(data, []byte{'\n'})
		fields := bytes.Fields(header)
		if !ok || len(fields) != 3 || string(fields[1]) != "blob" {
			return nil, fmt.Errorf("unexpected Git blob response")
		}
		size, err := strconv.Atoi(string(fields[2]))
		if err != nil || size < 1 || size >= 1024 || size >= len(rest) || rest[size] != '\n' {
			return nil, fmt.Errorf("invalid Git blob response size")
		}
		obj, found, err := parseLFSPointer(string(rest[:size]))
		if err != nil {
			return nil, fmt.Errorf("%q: %w", paths[string(fields[0])], err)
		}
		if found {
			obj.Path = paths[string(fields[0])]
			if previous, ok := objects[obj.OID]; ok && previous.Size != obj.Size {
				return nil, fmt.Errorf("LFS pointer size differs for %s", obj.OID)
			}
			objects[obj.OID] = obj
		}
		data = rest[size+1:]
	}
	result := make([]lfsObject, 0, len(objects))
	for _, obj := range objects {
		result = append(result, obj)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].OID < result[j].OID })
	return result, nil
}

func parseLFSPointer(data string) (lfsObject, bool, error) {
	const version = "version https://git-lfs.github.com/spec/v1"
	lines := strings.Split(strings.TrimSuffix(strings.ReplaceAll(data, "\r\n", "\n"), "\n"), "\n")
	if lines[0] != version {
		return lfsObject{}, false, nil
	}
	var obj lfsObject
	sizeRead := false
	for _, line := range lines[1:] {
		key, val, ok := strings.Cut(line, " ")
		switch {
		case ok && key == "oid" && obj.OID == "" && strings.HasPrefix(val, "sha256:"):
			obj.OID = strings.TrimPrefix(val, "sha256:")
		case ok && key == "size" && !sizeRead:
			n, err := strconv.ParseInt(val, 10, 64)
			if err != nil || n < 0 || n == math.MaxInt64 {
				return obj, false, fmt.Errorf("invalid LFS pointer size")
			}
			obj.Size, sizeRead = n, true
		case ok && strings.HasPrefix(key, "ext-"):
		default:
			return obj, false, fmt.Errorf("invalid LFS pointer field")
		}
	}
	if !sizeRead || !validSHA256(obj.OID) {
		return obj, false, fmt.Errorf("incomplete LFS pointer")
	}
	return obj, true, nil
}

type lfsAction struct {
	Href   string
	Header map[string]string
}
type lfsBatchResponse struct {
	Objects []struct {
		OID     string
		Size    *int64
		Actions map[string]lfsAction
		Error   *struct{ Code int }
	}
}

func (r *remote) lfsCheck(ctx context.Context, objects []lfsObject, hash bool) (map[string]lfsResult, error) {
	result := map[string]lfsResult{}
	const batchSize = 50
	for start := 0; start < len(objects); start += batchSize {
		group := objects[start:min(start+batchSize, len(objects))]
		if err := r.checkLFSBatch(ctx, group, hash, result); err != nil {
			for _, obj := range group {
				result[obj.OID] = lfsResult{"unverified", err.Error()}
			}
		}
	}
	return result, nil
}

func (r *remote) checkLFSBatch(ctx context.Context, group []lfsObject, hash bool, results map[string]lfsResult) error {
	const lfsJSON = "application/vnd.git-lfs+json"
	headers := http.Header{"Accept": []string{lfsJSON}, "Content-Type": []string{lfsJSON}}
	if r.token != "" {
		req := http.Request{Header: headers}
		if user := os.Getenv("FORGEJO_LFS_USER"); user != "" {
			req.SetBasicAuth(user, r.token)
		} else {
			headers.Set("Authorization", "Bearer "+r.token)
		}
	}
	payload, err := json.Marshal(struct {
		Operation string      `json:"operation"`
		Transfers []string    `json:"transfers"`
		Objects   []lfsObject `json:"objects"`
	}{"download", []string{"basic"}, group})
	if err != nil {
		return err
	}
	res, err := r.request(ctx, http.MethodPost, r.name()+".git/info/lfs/objects/batch", headers, payload)
	if err != nil {
		return fmt.Errorf("LFS batch request: %w", err)
	}
	defer res.Body.Close()
	var reply lfsBatchResponse
	if err := json.NewDecoder(res.Body).Decode(&reply); err != nil || reply.Objects == nil {
		return fmt.Errorf("invalid LFS batch response")
	}
	index := map[string][]int{}
	for i, obj := range reply.Objects {
		index[obj.OID] = append(index[obj.OID], i)
	}
	for _, obj := range group {
		matches := index[obj.OID]
		if len(matches) != 1 {
			results[obj.OID] = lfsResult{"unverified", "LFS response did not identify the object uniquely"}
			continue
		}
		actual := reply.Objects[matches[0]]
		if actual.Error != nil {
			status := "unverified"
			if actual.Error.Code == 404 || actual.Error.Code == 410 {
				status = "missing"
			}
			results[obj.OID] = lfsResult{status, fmt.Sprintf("Forgejo LFS returned object error %d", actual.Error.Code)}
			continue
		}
		action := actual.Actions["download"]
		dest, err := url.Parse(action.Href)
		if err != nil || !allowedURL(dest) || (r.repo.Scheme == "https" && dest.Scheme != "https") || actual.Size == nil || *actual.Size != obj.Size {
			results[obj.OID] = lfsResult{"unverified", "LFS response did not offer a valid download of the declared size"}
			continue
		}
		results[obj.OID] = lfsResult{"compared", "download offered"}
		if hash {
			results[obj.OID] = r.hashLFS(ctx, obj, action, headers, dest)
		}
	}
	return nil
}

func (r *remote) hashLFS(ctx context.Context, obj lfsObject, action lfsAction, batchHeaders http.Header, dest *url.URL) lfsResult {
	headers := http.Header{"Accept": []string{"application/octet-stream"}}
	if sameOrigin(dest, r.repo) {
		headers.Set("Authorization", batchHeaders.Get("Authorization"))
	}
	for key, value := range action.Header {
		headers.Set(key, value)
	}
	// A transfer header can be a temporary credential. Only follow redirects
	// that retain their origin when such headers were supplied.
	downloader := *r
	client := *r.http
	checkRedirect := client.CheckRedirect
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(action.Header) > 0 && !sameOrigin(req.URL, via[0].URL) {
			return http.ErrUseLastResponse
		}
		return checkRedirect(req, via)
	}
	downloader.http = &client
	res, err := downloader.request(ctx, http.MethodGet, action.Href, headers, nil)
	if err != nil {
		return lfsResult{"unverified", "could not download advertised LFS payload"}
	}
	defer res.Body.Close()
	hash := sha256.New()
	size, err := io.Copy(hash, io.LimitReader(res.Body, obj.Size+1))
	if err != nil {
		return lfsResult{"unverified", "could not read LFS payload"}
	}
	if size != obj.Size || hex.EncodeToString(hash.Sum(nil)) != obj.OID {
		return lfsResult{"changed", "LFS payload size or SHA-256 differs from the Git pointer"}
	}
	return lfsResult{"compared", "SHA-256 verified"}
}

func compareLFS(ctx context.Context, r *Report, source, target repository, options lfsOptions) {
	r.Coverage["lfs"] = Coverage{Scope: options.Ref + " tree, " + options.Mode}
	scanner, okA := source.(lfsSource)
	checker, okB := target.(lfsTarget)
	if !okA || !okB {
		r.add("unverified", "lfs", options.Ref, "LFS requires two live repositories")
		return
	}
	objects, err := scanner.lfsPointers(ctx, options.Ref)
	if err != nil {
		r.add("unverified", "lfs", options.Ref, err.Error())
		return
	}
	results, err := checker.lfsCheck(ctx, objects, options.Mode == "hash")
	if err != nil {
		r.add("unverified", "lfs", options.Ref, err.Error())
		return
	}
	for _, obj := range objects {
		result, ok := results[obj.OID]
		if !ok {
			result = lfsResult{"unverified", "no LFS result returned"}
		}
		if result.Status == "compared" {
			r.checked("lfs", 1)
			continue
		}
		if result.Status == "changed" {
			r.checked("lfs", 1)
		}
		r.add(result.Status, "lfs", obj.Path+" ("+obj.OID+")", result.Detail)
	}
}
