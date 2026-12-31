package cli

import (
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/skuirrels/apple-compose/internal/compose"
)

func (a *App) attachCommand() *cobra.Command {
	var index int
	var noStdin bool
	cmd := &cobra.Command{
		Use:   "attach [OPTIONS] SERVICE",
		Short: "Attach to a service's running container (output only)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := a.loadProjectOrName(cmd.Context(), nil, false)
			if err != nil {
				return err
			}
			if !noStdin {
				a.console.Warn("the container runtime cannot send input to a running container; showing its output only (Ctrl+C leaves it running)")
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			code, err := a.runner(p).Attach(ctx, args[0], index)
			if err != nil {
				return err
			}
			return exit(code)
		},
	}
	f := cmd.Flags()
	f.IntVar(&index, "index", 0, "Index of the container if service has multiple replicas")
	f.BoolVar(&noStdin, "no-stdin", false, "Do not attach STDIN")
	f.Bool("sig-proxy", false, "Accepted for compatibility: signals are not passed on")
	f.String("detach-keys", "", "Accepted for compatibility")
	_ = f.MarkHidden("sig-proxy")
	_ = f.MarkHidden("detach-keys")
	return cmd
}

func (a *App) commitCommand() *cobra.Command {
	var index int
	var author, message string
	var changes []string
	cmd := &cobra.Command{
		Use:   "commit [OPTIONS] SERVICE REPOSITORY[:TAG]",
		Short: "Create a new image from a service container's changes",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			// An image without the changes asked for would look like success.
			if len(changes) > 0 {
				return fmt.Errorf("--change is not supported by the container runtime; use a Dockerfile with `FROM %s`", args[1])
			}
			if author != "" || message != "" {
				a.console.Warn("--author and --message are ignored: the container runtime does not record them")
			}
			p, err := a.loadProjectOrName(cmd.Context(), nil, false)
			if err != nil {
				return err
			}
			return a.runner(p).Commit(cmd.Context(), args[0], index, args[1])
		},
	}
	f := cmd.Flags()
	f.IntVar(&index, "index", 0, "Index of the container if service has multiple replicas")
	f.StringVarP(&author, "author", "a", "", "Accepted for compatibility; ignored")
	f.StringVarP(&message, "message", "m", "", "Accepted for compatibility; ignored")
	f.StringArrayVarP(&changes, "change", "c", nil, "Not supported by the container runtime")
	f.BoolP("pause", "p", true, "Accepted for compatibility; ignored")
	_ = f.MarkHidden("change")
	_ = f.MarkHidden("pause")
	return cmd
}

func (a *App) exportCommand() *cobra.Command {
	var index int
	var output string
	cmd := &cobra.Command{
		Use:   "export [OPTIONS] SERVICE",
		Short: "Export a service container's filesystem as a tar archive",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := a.loadProjectOrName(cmd.Context(), nil, false)
			if err != nil {
				return err
			}
			return a.runner(p).Export(cmd.Context(), args[0], index, output)
		},
	}
	cmd.Flags().IntVar(&index, "index", 0, "Index of the container if service has multiple replicas")
	cmd.Flags().StringVarP(&output, "output", "o", "", "Write to a file, instead of STDOUT")
	return cmd
}

func (a *App) scaleCommand() *cobra.Command {
	var noDeps bool
	cmd := &cobra.Command{
		Use:   "scale [SERVICE=REPLICAS...]",
		Short: "Scale services",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			scale, err := parseScale(args)
			if err != nil {
				return err
			}
			var services []string
			for name := range scale {
				services = append(services, name)
			}
			p, err := a.loadProject(cmd.Context(), services, !noDeps)
			if err != nil {
				return err
			}
			if err := a.confirmRemote(false); err != nil {
				return err
			}
			code, err := a.runner(p).Up(cmd.Context(), compose.UpOptions{
				Detach: true, Scale: scale, Services: services, NoDeps: noDeps, Parallelism: a.g.parallel,
				IgnoreOrphans: truthy(a.env["COMPOSE_IGNORE_ORPHANS"]),
			})
			if err != nil {
				return err
			}
			return exit(code)
		},
	}
	cmd.Flags().BoolVar(&noDeps, "no-deps", false, "Don't start linked services")
	return cmd
}

func (a *App) statsCommand() *cobra.Command {
	var o compose.StatsOptions
	cmd := &cobra.Command{
		Use:   "stats [OPTIONS] [SERVICE]",
		Short: "Display a live stream of container(s) resource usage statistics",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				o.Service = args[0]
			}
			p, err := a.loadProjectOrName(cmd.Context(), nil, false)
			if err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return a.runner(p).Stats(ctx, o)
		},
	}
	f := cmd.Flags()
	f.BoolVar(&o.NoStream, "no-stream", false, "Disable streaming stats and only pull the first result")
	f.BoolVar(&o.AllProjects, "all-projects", false, "Show the containers of all projects")
	f.StringVar(&o.Format, "format", "", "Format output: 'table', 'json' or a Go TEMPLATE")
	f.BoolP("all", "a", false, "Accepted for compatibility: stopped containers have no statistics")
	f.Bool("no-trunc", false, "Accepted for compatibility")
	_ = f.MarkHidden("all")
	_ = f.MarkHidden("no-trunc")
	return cmd
}

func (a *App) volumesCommand() *cobra.Command {
	var quiet bool
	var format string
	cmd := &cobra.Command{
		Use:   "volumes [OPTIONS] [SERVICE...]",
		Short: "List volumes",
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := a.loadProjectOrName(cmd.Context(), nil, false)
			if err != nil {
				return err
			}
			return a.runner(p).Volumes(cmd.Context(), args, quiet, format)
		},
	}
	cmd.Flags().BoolVarP(&quiet, "quiet", "q", false, "Only display volume names")
	cmd.Flags().StringVar(&format, "format", "table", "Format output: 'table', 'json' or a Go TEMPLATE")
	return cmd
}
