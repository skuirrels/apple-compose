package dockercli

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/template"

	"github.com/skuirrels/apple-compose/internal/ui"
)

// renderInspect prints inspect results: a JSON array by default, or one
// template result per item.
func renderInspect(w io.Writer, format string, items []any) error {
	format = ui.Unescape(format)
	if format == "" || format == "json" {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "    ")
		return enc.Encode(items)
	}
	tmpl, err := template.New("inspect").Funcs(ui.TemplateFuncs).Parse(format)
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

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// shortID renders an identifier the way Docker does: digests lose their
// prefix and everything is cut to twelve characters unless --no-trunc.
func shortID(id string, noTrunc bool) string {
	id = strings.TrimPrefix(id, "sha256:")
	if noTrunc {
		return id
	}
	return truncate(id, 12)
}

// humanSize renders bytes with Docker's units.
func humanSize(b int64) string {
	const unit = 1000.0
	if b < 1000 {
		return fmt.Sprintf("%dB", b)
	}
	v := float64(b)
	units := []string{"kB", "MB", "GB", "TB"}
	i := -1
	for v >= unit && i < len(units)-1 {
		v /= unit
		i++
	}
	return fmt.Sprintf("%.3g%s", v, units[i])
}

// parseFilters turns repeated --filter key=value flags into a map of lists.
func parseFilters(filters []string) (map[string][]string, error) {
	out := map[string][]string{}
	for _, f := range filters {
		k, v, ok := strings.Cut(f, "=")
		if !ok {
			return nil, fmt.Errorf("invalid filter %q, expected key=value", f)
		}
		out[k] = append(out[k], v)
	}
	return out, nil
}
