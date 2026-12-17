package main

import (
	"encoding/json"
	"fmt"
	"html"
	"io"
	"sort"
	"strings"
)

func resultCode(r Report) int {
	if !r.Complete {
		return 2
	}
	if len(r.Findings) > 0 {
		return 1
	}
	return 0
}

func writeReports(w io.Writer, format string, reports []Report, batch bool) error {
	if format == "json" {
		encoder := json.NewEncoder(w)
		encoder.SetIndent("", "  ")
		if batch {
			return encoder.Encode(reports)
		}
		return encoder.Encode(reports[0])
	}
	for _, report := range reports {
		var err error
		if format == "markdown" {
			err = printMarkdown(w, report)
		} else {
			err = printReport(w, report)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func md(s string) string {
	// Use HTML entities so repository text cannot introduce Markdown links,
	// table separators, raw tags or line breaks in generated reports.
	s = strings.Join(strings.Fields(s), " ")
	replace := strings.NewReplacer("|", "&#124;", "[", "&#91;", "]", "&#93;", "`", "&#96;", "*", "&#42;", "_", "&#95;", "~", "&#126;", "\\", "&#92;")
	return replace.Replace(html.EscapeString(s))
}

func mdLink(label, addr string) string {
	if addr == "" {
		return ""
	}
	addr = strings.NewReplacer("(", "%28", ")", "%29").Replace(addr)
	return "[" + label + "](" + addr + ")"
}

func printMarkdown(w io.Writer, r Report) error {
	var b strings.Builder
	fmt.Fprintln(&b, "## ForgeCheck cutover report")
	if r.Demo {
		fmt.Fprintln(&b, "\nSynthetic demo repositories.")
	}
	fmt.Fprintf(&b, "\n**GitHub:** %s  \n**Forgejo:** %s\n", md(r.Source), md(r.Target))
	if r.Baseline != nil {
		fmt.Fprintf(&b, "\nSource baseline captured at %s UTC.\n", r.Baseline.CapturedAt.UTC().Format("2006-01-02 15:04:05"))
	}
	if !r.Complete {
		fmt.Fprintln(&b, "\n**Incomplete.** Review unverified checks.")
	} else if len(r.Findings) == 0 {
		fmt.Fprintln(&b, "\nNo differences in the checks performed.")
	}
	fmt.Fprintln(&b, "\n| Check | Scope | Compared | Missing | Changed | Unverified |")
	fmt.Fprintln(&b, "| --- | --- | ---: | ---: | ---: | ---: |")
	keys := make([]string, 0, len(r.Coverage))
	for key := range r.Coverage {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		c := r.Coverage[key]
		fmt.Fprintf(&b, "| %s | %s | %d | %d | %d | %d |\n", md(key), md(c.Scope), c.Compared, c.Missing, c.Changed, c.Unverified)
	}
	if len(r.Findings) > 0 {
		fmt.Fprintln(&b, "\n| Status | Check | Item | Evidence | Records |")
		fmt.Fprintln(&b, "| --- | --- | --- | --- | --- |")
		for _, f := range r.Findings {
			var links []string
			if f.SourceURL != "" {
				links = append(links, mdLink("GitHub", f.SourceURL))
			}
			if f.TargetURL != "" {
				links = append(links, mdLink("Forgejo", f.TargetURL))
			}
			fmt.Fprintf(&b, "| %s | %s | %s | %s | %s |\n", md(f.Status), md(f.Kind), md(f.Item), md(f.Detail), strings.Join(links, " · "))
		}
	}
	fmt.Fprintln(&b)
	_, err := io.WriteString(w, b.String())
	return err
}
