# ForgeCheck

Verify what survived a move from GitHub to Forgejo or Codeberg. ForgeCheck compares repository data, produces a cutover report, and works locally with read-only access to both forges.

## Try the demo

Get an archive from the [GitHub releases page](https://github.com/yashvardhan24101-source/ForgeCheck/releases) or build from this checkout with Go 1.23 or newer.

```sh
go build -o forgecheck .
./forgecheck demo --markdown
```

On PowerShell, build with `go build -o forgecheck.exe .` and run `.\forgecheck.exe demo --markdown`. The v0.2 demo works offline without Git or credentials. It returns exit code `1` for the planted differences. The report links GitHub PR #18 to Forgejo PR #4 and identifies GitHub comment 502 as missing from the destination discussion. Both PRs are merged, so checking only the PR count or state would miss the loss.

## Compare a migration

Git must be on your PATH for live comparisons. Pass the normal repository web URLs. HTTPS is required except for loopback development instances. Put flags before URLs.

```sh
./forgecheck compare --markdown https://github.com/OWNER/REPO https://codeberg.org/OWNER/REPO > cutover.md
./forgecheck compare --json --hash-assets --timeout 10m https://github.com/OWNER/REPO https://codeberg.org/OWNER/REPO
```

| Check | Coverage |
| --- | --- |
| Git refs | Compares source branch and tag object IDs. An annotated tag's object ID is compared directly. |
| Issues and PRs | Matches a unique normalized title and body or an explicit number mapping. Compares state, including merged versus closed without merging for PRs, plus the head commit and base branch when both forges provide them. |
| Discussion | Compares top-level comment bodies, including repeated copies. Leading and trailing whitespace and line endings are normalized. Rewrites can appear missing. Review summaries, inline review anchors, authors, timestamps, and ordering are outside this check. |
| Releases | Matches published releases by tag and uploaded assets by filename. The default compares sizes. `--hash-assets` streams both matched assets and compares SHA-256. |
| Git LFS | Opt in with `--lfs availability` or `--lfs hash`. See scope below. |

Extra destination items are allowed. The Markdown and JSON summaries count compared records and findings. A record can yield more than one finding. A child check may have no items to compare if the parent record is missing. Run while both repos are quiet and after the import has finished.

### Map issue and PR numbers explicitly

Use `--map numbers.json` with `compare` or `verify` when a rewritten title or body makes automatic matching uncertain. Keys are GitHub numbers and values are Forgejo numbers. The file must map each destination number at most once per kind. A mapping pairs the records and still reports any content differences.

```json
{"issues":{"7":2},"pulls":{"18":4}}
```

## Check multiple mirrors

List explicit pairs in a JSON file such as `mirrors.json`. Each pair may supply a `mapping` for a full audit or `refs` for a refs-only check.

```json
{
  "repositories": [
    {
      "source": "https://github.com/OWNER/PROJECT",
      "target": "https://codeberg.org/OWNER/PROJECT",
      "refs": ["refs/heads/main"]
    }
  ]
}
```

```sh
./forgecheck batch --refs-only --markdown mirrors.json
./forgecheck compare --refs-only --direction forgejo-to-github --ref refs/heads/main https://github.com/OWNER/PROJECT https://codeberg.org/OWNER/PROJECT
```

The default authority is GitHub. `--direction forgejo-to-github` makes Forgejo authoritative for refs-only scans. Each pair's `refs` overrides the repeated CLI `--ref` list. An empty list checks every branch and tag on the authoritative side. Drift means missing or different refs. The check does not infer commit ancestry or wait for an expected sync lag.

Run the batch command on your existing cron or CI schedule. In GitHub Actions, upload the report with an `if: always()` artifact step to keep evidence when differences cause exit code 1. Batch output includes every pair, including malformed or inaccessible pairs, and the highest exit code determines the run result.

## Inspect Git LFS files

```sh
./forgecheck compare --lfs availability https://github.com/OWNER/REPO https://codeberg.org/OWNER/REPO
./forgecheck compare --lfs hash --lfs-ref refs/tags/v1.0.0 https://github.com/OWNER/REPO https://codeberg.org/OWNER/REPO
```

ForgeCheck fetches one source Git tree into a temporary bare repository and scans it for LFS pointers. The default is the source's default branch tip. It deduplicates objects by SHA-256 and reports an example path. Availability mode checks whether Forgejo offers a download for each object. Hash mode retrieves the destination bytes and verifies them against the source pointer. Repository-level access errors are unverified. Per-object missing or gone responses are reported as missing. The check covers the selected tree, and uses the standard HTTPS LFS endpoint rather than custom LFS servers or historical traversal.

Public LFS objects may work anonymously. To use username-and-token authentication for the destination LFS endpoint, set `FORGEJO_LFS_USER` with `FORGEJO_TOKEN`. Allow enough time and bandwidth for hash mode.

## Save a source baseline

```sh
./forgecheck capture --out before.json https://github.com/OWNER/REPO
./forgecheck verify --markdown before.json https://codeberg.org/OWNER/REPO
```

Capture before cutover and verify later without contacting GitHub. The baseline records its schema and capture interval, refs, discussion digests, issue and PR identifiers and states, and release inventory. Add `--hash-assets` to capture release asset digests. Verification uses the saved asset comparison mode. Raw issue and comment text, tokens, and asset download URLs are omitted. Ref names, release and asset names, IDs, and content digests still warrant private handling.

Capture requires all supported reads to succeed and checks that source refs stayed stable during the scan. Capture is an audit inventory from a time interval. Work against a quiet source, since metadata can change without a ref moving. Baselines exclude LFS and never overwrite an existing file.

## Credentials and exit codes

Set `GITHUB_TOKEN` and `FORGEJO_TOKEN` as needed for read-only API access. Git uses its configured credential helper for private Git refs. Some private Forgejo instances require a browser session for release downloads, which the CLI reports as unverified. The default overall timeout is five minutes. ForgeCheck honors applicable retry/reset headers within a per-request wait budget of 30 seconds and an overall timeout. Larger waits appear as unverified with a retry time.

| Exit | Meaning |
| --- | --- |
| `0` | Completed without differences in scope |
| `1` | Completed and found differences |
| `2` | Invalid input, failed capture, or incomplete verification |

A clean report covers the checks listed above. Wikis, labels, permissions, Actions, package registries, and review-thread anchoring are outside v0.2. Review private reports before sharing.

## Develop

Run `go test ./...`, `go vet ./...`, and `go build ./...`. The automated tests use local HTTP and Git fixtures. See [CONTRIBUTING.md](CONTRIBUTING.md) for ways to help.
