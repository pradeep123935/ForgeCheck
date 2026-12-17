# ForgeCheck

See what went missing when you moved a repository from GitHub to Forgejo or Codeberg. ForgeCheck runs locally and compares the two repositories using Git and read-only HTTP requests.

## Download

Get the Windows, macOS, or Linux archive from the [latest release](https://github.com/yashvardhan24101-source/ForgeCheck/releases/latest). Extract it and run the demo below. Git is required for live comparisons.

## Build and run

You need Go 1.23 or newer. Live comparisons also need Git on your PATH.

```sh
go build -o forgecheck .
./forgecheck compare https://github.com/OWNER/REPO https://codeberg.org/OWNER/REPO
```

On Windows PowerShell, build with `go build -o forgecheck.exe .` and use `.\forgecheck.exe` for the commands below. For self-hosted Forgejo, pass the repository's normal web URL. HTTPS is required except for loopback development instances.

### Demo

Run this without accounts, Git, or a network connection. The demo compares two synthetic repositories and returns exit code `1` because their differences are intentional.

```sh
./forgecheck demo
```

```text
ForgeCheck demo (synthetic repositories)
github.com/example/atlas -> codeberg.org/example/atlas
Asset check: name and SHA-256
CHANGED asset "v1.0.0/atlas-linux.zip" — SHA-256 differs
MISSING asset "v1.0.0/checksums.txt" — absent from the Forgejo release
MISSING comment "#7 \"Document installation\"" — GitHub comment 104 has no body match on Forgejo #2
MISSING ref "refs/heads/maintenance" — absent from Forgejo
4 difference(s) found.
```

## What it checks

- **Branches and tags.** Compares published ref names and object IDs. An annotated tag's object ID is compared directly.
- **Open and closed issues.** Matches a unique normalized title and body across repositories, even if the issue number changed. Compares open or closed state. Duplicate content or the same title with different content is reported as unverified.
- **Issue comments.** Checks whether all source comment bodies appear in the matched destination thread, including repeated copies. Matching ignores leading and trailing whitespace and line-ending differences. Rewritten text can appear missing. Comment authors, timestamps, and ordering are outside the comparison.
- **Published releases and attached files.** Matches releases by tag and attachments by filename. The default compares file sizes. Use `--hash-assets` to stream both downloads and compare SHA-256, including same-size files.

This is a source-to-destination check. Extra destination items are allowed. Pull requests and reviews, Git LFS file contents, wikis, labels, permissions, Actions, and package registries are outside the first release. Run after the import finishes and while both repositories are quiet. A clean report covers the checks listed above.

## JSON output and credentials

```sh
./forgecheck compare --json --hash-assets --timeout 10m https://github.com/OWNER/REPO https://codeberg.org/OWNER/REPO
```

Use flags before the repository URLs. The default overall timeout is five minutes. Hashing downloads both copies of every matched attachment, so allow time and bandwidth for large releases.

Public repositories normally work anonymously. Set `GITHUB_TOKEN` and `FORGEJO_TOKEN` in the environment for API access or higher rate limits. Use read-only repository access. Git uses its own configured credential helper for private refs. Some private Forgejo instances require a web session to download attachments, in which case the hash check reports the file as unverified. The CLI does not retry rate limits. Rerun when the limit resets.

| Exit | Meaning |
| --- | --- |
| `0` | No differences in the checks performed |
| `1` | Comparison completed and found missing or changed items |
| `2` | Invalid command or incomplete comparison. Inspect the unverified items and rerun. |

A report treats read failures as unverified rather than missing. Successful checks still appear alongside an incomplete one. Repository names, asset names, and issue titles can appear in output, so review reports from private repositories before sharing.

## Develop

See [Contributing](CONTRIBUTING.md) for the local checks and starter issues.

```sh
go test ./...
go vet ./...
```

The tests use local HTTP fixtures. Good first contributions include reproducible examples of issue normalization, additional pagination cases, and test coverage against another Forgejo version. Use synthetic issue text and attachment data in fixtures.
