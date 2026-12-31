package cli

import (
	"strings"

	"github.com/spf13/cobra"

	"github.com/skuirrels/apple-compose/internal/compose"
)

func (a *App) psCommand() *cobra.Command {
	var o compose.PsOptions
	var filter string
	cmd := &cobra.Command{
		Use:   "ps [OPTIONS] [SERVICE...]",
		Short: "List containers",
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := a.loadProjectOrName(cmd.Context(), nil, false)
			if err != nil {
				return err
			}
			o.Services = args
			// Nothing keeps a running health state, so it costs a probe; one
			// is made where the output has a field for it.
			if !cmd.Flags().Changed("health") {
				o.Health = !o.Quiet && !o.ServicesOnly && (o.Format == "json" || strings.Contains(o.Format, ".Health"))
			}
			if filter != "" {
				if k, v, ok := strings.Cut(filter, "="); ok && k == "status" {
					o.Status = append(o.Status, v)
				}
			}
			return a.runner(p).Ps(cmd.Context(), o)
		},
	}
	f := cmd.Flags()
	f.BoolVarP(&o.All, "all", "a", false, "Show all stopped containers (including those created by the run command)")
	f.StringArrayVar(&o.Status, "status", nil, "Filter services by status. Values: [paused | restarting | removing | running | dead | created | exited]")
	f.StringVar(&filter, "filter", "", "Filter services by a property (supported filters: status)")
	f.BoolVarP(&o.Quiet, "quiet", "q", false, "Only display IDs")
	f.BoolVar(&o.ServicesOnly, "services", false, "Display services")
	f.StringVar(&o.Format, "format", "table", `Format output: 'table', 'json' (one object per line), 'table TEMPLATE' or a Go TEMPLATE such as '{{.Name}}'`)
	f.BoolVar(&o.Orphans, "orphans", true, "Include orphaned services (not declared by project)")
	f.BoolVar(&o.Health, "health", false, "Probe healthchecks and show health in the status column (on by default for formats with a Health field)")
	f.BoolVar(&o.NoTrunc, "no-trunc", false, "Don't truncate output")
	return cmd
}
