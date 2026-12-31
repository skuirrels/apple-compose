package ui

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/template"
)

// TemplateFuncs mirrors the helpers Docker offers in --format templates.
var TemplateFuncs = template.FuncMap{
	"json": func(v any) string {
		b, _ := json.Marshal(v)
		return string(b)
	},
	"join":  strings.Join,
	"lower": strings.ToLower,
	"upper": strings.ToUpper,
	"title": func(s string) string {
		if s == "" {
			return s
		}
		return strings.ToUpper(s[:1]) + s[1:]
	},
	"split":    strings.Split,
	"truncate": func(s string, n int) string { return s[:min(len(s), max(n, 0))] },
	"pad": func(s string, left, right int) string {
		return strings.Repeat(" ", left) + s + strings.Repeat(" ", right)
	},
}

// Unescape applies the escape sequences Docker accepts inside --format
// strings, so `{{.Names}}\t{{.Status}}` separates columns with a tab.
func Unescape(format string) string {
	r := strings.NewReplacer(`\t`, "\t", `\n`, "\n", `\\`, `\`)
	return r.Replace(format)
}

// Render prints items the way Docker's --format does: a table by default,
// one JSON object per line for "json", or a Go template per item.
func Render(w io.Writer, format string, items []any, headers []string, row func(any) []string) error {
	format = Unescape(format)
	switch {
	case format == "" || format == "table":
		var rows [][]string
		for _, it := range items {
			rows = append(rows, row(it))
		}
		Table(w, headers, rows)
		return nil
	case format == "json":
		enc := json.NewEncoder(w)
		for _, it := range items {
			if err := enc.Encode(it); err != nil {
				return err
			}
		}
		return nil
	case strings.HasPrefix(format, "table "):
		tmpl, err := template.New("row").Funcs(TemplateFuncs).Parse(strings.TrimPrefix(format, "table "))
		if err != nil {
			return fmt.Errorf("invalid --format: %w", err)
		}
		var rows [][]string
		for _, it := range items {
			var b strings.Builder
			if err := tmpl.Execute(&b, it); err != nil {
				return err
			}
			rows = append(rows, strings.Split(b.String(), "\t"))
		}
		var head []string
		for _, field := range strings.Split(strings.TrimPrefix(format, "table "), "\t") {
			head = append(head, strings.ToUpper(strings.Trim(strings.TrimSpace(field), "{}. ")))
		}
		Table(w, head, rows)
		return nil
	default:
		tmpl, err := template.New("row").Funcs(TemplateFuncs).Parse(format)
		if err != nil {
			return fmt.Errorf("invalid --format: %w", err)
		}
		for _, it := range items {
			if err := tmpl.Execute(w, it); err != nil {
				return err
			}
			fmt.Fprintln(w)
		}
		return nil
	}
}
