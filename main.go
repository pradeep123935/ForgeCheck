package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"time"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func usage(w io.Writer) {
	fmt.Fprintln(w, `Usage:
  forgecheck compare [options] GITHUB_URL FORGEJO_URL
  forgecheck batch [options] CONFIG.json
  forgecheck capture --out BASELINE.json [--hash-assets] GITHUB_URL
  forgecheck verify [options] BASELINE.json FORGEJO_URL
  forgecheck demo [--json | --markdown]

Use flags before positional arguments. Run COMMAND --help for flags.`)
}

type refsFlag []string

func (r *refsFlag) String() string { return strings.Join(*r, ",") }
func (r *refsFlag) Set(value string) error {
	if !validRef(value) {
		return fmt.Errorf("use a full Git ref such as refs/heads/main")
	}
	*r = append(*r, value)
	return nil
}

func validRef(value string) bool {
	return (strings.HasPrefix(value, "refs/heads/") || strings.HasPrefix(value, "refs/tags/")) &&
		!strings.Contains(value, "..") && !strings.Contains(value, "@{") && !strings.HasSuffix(value, "/") &&
		!strings.ContainsAny(value, " :*?[\\^~\t\r\n\x00")
}

type cliOptions struct {
	format      string
	mappingFile string
	outputPath  string
	direction   string
	audit       auditOptions
	timeout     time.Duration
	refs        refsFlag
}

func run(ctx context.Context, args []string, out, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		usage(out)
		return 0
	}
	mode := args[0]
	flags := flag.NewFlagSet(mode, flag.ContinueOnError)
	flags.SetOutput(stderr)
	opts := cliOptions{timeout: 5 * time.Minute, direction: "github-to-forgejo"}
	asJSON, asMarkdown := false, false
	switch mode {
	case "compare", "batch", "capture", "verify", "demo":
	default:
		fmt.Fprintln(stderr, "Unknown command. Run forgecheck --help.")
		return 2
	}
	if mode != "capture" {
		flags.BoolVar(&asJSON, "json", false, "write a JSON report")
		flags.BoolVar(&asMarkdown, "markdown", false, "write a Markdown report")
	}
	if mode != "demo" {
		flags.DurationVar(&opts.timeout, "timeout", opts.timeout, "maximum run time")
	}
	if mode == "compare" || mode == "batch" || mode == "capture" {
		flags.BoolVar(&opts.audit.HashAssets, "hash-assets", false, "compare SHA-256 of release downloads")
	}
	if mode == "compare" || mode == "verify" {
		flags.StringVar(&opts.mappingFile, "map", "", "JSON issue and PR number mappings")
	}
	if mode == "compare" || mode == "batch" {
		flags.BoolVar(&opts.audit.RefsOnly, "refs-only", false, "only compare Git refs for mirror drift")
		flags.StringVar(&opts.direction, "direction", opts.direction, "refs-only source direction: github-to-forgejo or forgejo-to-github")
		flags.Var(&opts.refs, "ref", "limit mirror comparison to a full Git ref (repeatable)")
	}
	if mode == "compare" {
		flags.StringVar(&opts.audit.LFS.Mode, "lfs", "", "check destination LFS availability or hash")
		flags.StringVar(&opts.audit.LFS.Ref, "lfs-ref", "HEAD", "inspect a specific source ref instead of its default tip")
	}
	if mode == "capture" {
		flags.StringVar(&opts.outputPath, "out", "", "new file for the captured inventory")
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	opts.audit.Refs = opts.refs
	if asJSON {
		opts.format = "json"
	}
	if asMarkdown {
		opts.format = "markdown"
	}
	if asJSON && asMarkdown {
		fmt.Fprintln(stderr, "Choose either --json or --markdown.")
		return 2
	}
	if err := opts.validate(); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	ctx, cancel := context.WithTimeout(ctx, opts.timeout)
	defer cancel()
	reports, err := execute(ctx, mode, flags.Args(), opts)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if len(reports) == 0 {
		fmt.Fprintf(out, "Captured source baseline at %s\n", opts.outputPath)
		return 0
	}
	if err := writeReports(out, opts.format, reports, mode == "batch"); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	code := 0
	for _, report := range reports {
		code = max(code, resultCode(report))
	}
	return code
}

func (o *cliOptions) validate() error {
	if o.timeout <= 0 {
		return fmt.Errorf("timeout must be positive")
	}
	switch o.direction {
	case "github-to-forgejo":
	case "forgejo-to-github":
		o.audit.Reverse = true
	default:
		return fmt.Errorf("invalid mirror direction")
	}
	if !o.audit.RefsOnly && (o.audit.Reverse || len(o.audit.Refs) > 0) {
		return fmt.Errorf("--direction and --ref require --refs-only")
	}
	if o.audit.RefsOnly && (o.audit.HashAssets || o.audit.LFS.Mode != "" || o.mappingFile != "") {
		return fmt.Errorf("--refs-only cannot be combined with asset, LFS, or issue mapping checks")
	}
	switch o.audit.LFS.Mode {
	case "":
		if o.audit.LFS.Ref != "" && o.audit.LFS.Ref != "HEAD" {
			return fmt.Errorf("--lfs-ref requires --lfs")
		}
	case "availability", "hash":
		if o.audit.LFS.Ref != "HEAD" && !validRef(o.audit.LFS.Ref) {
			return fmt.Errorf("use HEAD or a full Git ref for --lfs-ref")
		}
	default:
		return fmt.Errorf("--lfs must be availability or hash")
	}
	if o.mappingFile != "" {
		if err := readJSON(o.mappingFile, &o.audit.Mapping); err != nil {
			return err
		}
		if err := validateMappings(o.audit.Mapping); err != nil {
			return err
		}
	}
	return nil
}

func sourceRemote(raw string) (*remote, error) {
	return newRemote(raw, true, os.Getenv("GITHUB_TOKEN"))
}
func targetRemote(raw string) (*remote, error) {
	return newRemote(raw, false, os.Getenv("FORGEJO_TOKEN"))
}

func execute(ctx context.Context, mode string, args []string, opts cliOptions) ([]Report, error) {
	switch mode {
	case "demo":
		if len(args) != 0 {
			return nil, fmt.Errorf("demo does not take repository arguments")
		}
		a, b := demoRepos()
		report := audit(ctx, a, b, auditOptions{HashAssets: true})
		report.Demo = true
		return []Report{report}, nil
	case "compare":
		if len(args) != 2 {
			return nil, fmt.Errorf("compare needs a GitHub URL and a Forgejo URL")
		}
		report, err := comparePair(ctx, repoPair{Source: args[0], Target: args[1]}, opts.audit)
		if err != nil {
			return nil, err
		}
		return []Report{report}, nil
	case "batch":
		if len(args) != 1 {
			return nil, fmt.Errorf("batch needs one JSON config file")
		}
		var config batchConfig
		if err := readJSON(args[0], &config); err != nil {
			return nil, err
		}
		return runBatch(ctx, config, opts.audit), nil
	case "capture":
		if len(args) != 1 || opts.outputPath == "" {
			return nil, fmt.Errorf("capture needs --out FILE and a GitHub URL")
		}
		if _, err := os.Lstat(opts.outputPath); !errors.Is(err, os.ErrNotExist) {
			if err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("baseline file already exists")
		}
		source, err := sourceRemote(args[0])
		if err != nil {
			return nil, err
		}
		b, err := capture(ctx, source, opts.audit.HashAssets)
		if err != nil {
			return nil, err
		}
		return nil, saveBaseline(opts.outputPath, b)
	case "verify":
		if len(args) != 2 {
			return nil, fmt.Errorf("verify needs a baseline file and a Forgejo URL")
		}
		var b baseline
		if err := readJSON(args[0], &b); err != nil {
			return nil, err
		}
		if err := b.validate(); err != nil {
			return nil, err
		}
		target, err := targetRemote(args[1])
		if err != nil {
			return nil, err
		}
		opts.audit.HashAssets = b.HashAssets
		report := audit(ctx, &b, target, opts.audit)
		report.Baseline = &b.baselineInfo
		return []Report{report}, nil
	}
	return nil, fmt.Errorf("unknown command")
}

func readJSON(path string, output any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	d := json.NewDecoder(f)
	d.DisallowUnknownFields()
	if err := d.Decode(output); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if err := d.Decode(new(any)); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%s: expected exactly one JSON value", path)
	}
	return nil
}

func saveBaseline(path string, b *baseline) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(f)
	encoder.SetIndent("", "  ")
	writeErr := encoder.Encode(b)
	closeErr := f.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		_ = os.Remove(path)
		return fmt.Errorf("write baseline: %w", err)
	}
	return nil
}

type repoPair struct {
	Source  string   `json:"source"`
	Target  string   `json:"target"`
	Refs    []string `json:"refs,omitempty"`
	Mapping mappings `json:"mapping,omitempty"`
}
type batchConfig struct {
	Repositories []repoPair `json:"repositories"`
}

func comparePair(ctx context.Context, pair repoPair, opts auditOptions) (Report, error) {
	a, err := sourceRemote(pair.Source)
	if err != nil {
		return Report{}, fmt.Errorf("GitHub: %w", err)
	}
	b, err := targetRemote(pair.Target)
	if err != nil {
		return Report{}, fmt.Errorf("Forgejo: %w", err)
	}
	return audit(ctx, a, b, opts), nil
}

func runBatch(ctx context.Context, config batchConfig, options auditOptions) []Report {
	if len(config.Repositories) == 0 {
		r := newReport("", "")
		r.add("unverified", "batch", "configuration", "no repository pairs supplied")
		return []Report{r}
	}
	reports := make([]Report, 0, len(config.Repositories))
	for i, pair := range config.Repositories {
		opts := options
		opts.Mapping = pair.Mapping
		if len(pair.Refs) > 0 {
			opts.Refs = pair.Refs
		}
		err := validatePair(pair, opts)
		if err == nil {
			var report Report
			report, err = comparePair(ctx, pair, opts)
			if err == nil {
				reports = append(reports, report)
				continue
			}
		}
		// Invalid input can itself include secrets. Report its position only.
		report := newReport("", "")
		report.add("unverified", "batch", fmt.Sprintf("pair %d", i+1), err.Error())
		reports = append(reports, report)
	}
	return reports
}

func validatePair(pair repoPair, options auditOptions) error {
	if err := validateMappings(pair.Mapping); err != nil {
		return err
	}
	if options.RefsOnly && (len(pair.Mapping.Issues) > 0 || len(pair.Mapping.Pulls) > 0) {
		return fmt.Errorf("mappings require a full comparison")
	}
	if !options.RefsOnly && len(pair.Refs) > 0 {
		return fmt.Errorf("pair refs require --refs-only")
	}
	for _, ref := range pair.Refs {
		if !validRef(ref) {
			return fmt.Errorf("pair contains an invalid Git ref")
		}
	}
	return nil
}
