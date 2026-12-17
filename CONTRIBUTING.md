# Contributing to ForgeCheck

Start with the [good first issues](https://github.com/yashvardhan24101-source/ForgeCheck/labels/good%20first%20issue). If you found a comparison problem, include the ForgeCheck and Forgejo versions, the command flags, and a minimal synthetic or redacted example. Remove tokens, signed download links, and private issue content.

Build and check your changes locally:

```sh
go fmt ./...
go test ./...
go vet ./...
go build .
```

Use the local HTTP fixture in `main_test.go` for API behavior. Use the offline demo fixtures in `demo.go` for comparison behavior. These checks run without real repositories or credentials.

In your pull request, explain the behavior you changed and how you verified it. GitHub Actions runs the Go checks on Linux, Windows, and macOS.
