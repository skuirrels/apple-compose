package dockercli

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/skuirrels/apple-compose/internal/engine"
)

// anonymousVolumeLabel marks the volumes the runtime names itself.
const anonymousVolumeLabel = "com.apple.container.resource.anonymous"

// volumeRow is the shape Docker's `volume ls --format json` prints.
type volumeRow struct {
	Driver     string `json:"Driver"`
	Name       string `json:"Name"`
	Mountpoint string `json:"Mountpoint"`
	Labels     string `json:"Labels"`
	Scope      string `json:"Scope"`
	Size       string `json:"Size"`
}

func toVolumeRow(v engine.Volume) volumeRow {
	return volumeRow{
		Driver:     "local",
		Name:       v.ID,
		Mountpoint: v.Configuration.Source,
		Labels:     labelsOf(v.Configuration.Labels),
		Scope:      "local",
		Size:       humanSize(v.Configuration.SizeInBytes),
	}
}

// volumeInspectView is a Docker-shaped volume record.
type volumeInspectView struct {
	Name       string
	Driver     string
	Mountpoint string
	CreatedAt  string
	Labels     map[string]any
	Options    map[string]any
	Scope      string
	Runtime    map[string]any `json:"Runtime"`
}

func toVolumeInspect(raw map[string]any) volumeInspectView {
	cfg, _ := raw["configuration"].(map[string]any)
	v := volumeInspectView{Name: fmt.Sprint(raw["id"]), Driver: "local", Scope: "local", Runtime: raw}
	v.Mountpoint, _ = cfg["source"].(string)
	v.CreatedAt, _ = cfg["creationDate"].(string)
	v.Labels, _ = cfg["labels"].(map[string]any)
	v.Options, _ = cfg["options"].(map[string]any)
	return v
}

func (a *App) volumeCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "volume", Short: "Manage volumes"}

	var quiet bool
	var format string
	var filters []string
	ls := &cobra.Command{
		Use:     "ls [OPTIONS]",
		Aliases: []string{"list"},
		Short:   "List volumes",
		RunE: func(cmd *cobra.Command, args []string) error {
			fl, err := parseFilters(filters)
			if err != nil {
				return err
			}
			vols, err := a.eng.ListVolumes(cmd.Context())
			if err != nil {
				return err
			}
			var items []any
			for _, v := range vols {
				if !matchVolume(v, fl) {
					continue
				}
				if quiet {
					fmt.Fprintln(a.console.Out, v.ID)
					continue
				}
				items = append(items, toVolumeRow(v))
			}
			if quiet {
				return nil
			}
			return render(a.console.Out, format, items, []string{"DRIVER", "VOLUME NAME"}, func(it any) []string {
				r := it.(volumeRow)
				return []string{r.Driver, r.Name}
			})
		},
	}
	ls.Flags().BoolVarP(&quiet, "quiet", "q", false, "Only display volume names")
	ls.Flags().StringVar(&format, "format", "", `Format output using a custom template: 'table', 'table TEMPLATE', 'json', or a Go template`)
	ls.Flags().StringArrayVarP(&filters, "filter", "f", nil, "Provide filter values (e.g. \"dangling=true\")")

	var driver string
	var labels, opts []string
	create := &cobra.Command{
		Use:   "create [OPTIONS] [VOLUME]",
		Short: "Create a volume",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if driver != "" && driver != "local" {
				a.warn("--driver %s is ignored: the container runtime has one volume driver", driver)
			}
			name := ""
			if len(args) == 1 {
				name = args[0]
			}
			cargs := []string{"volume", "create"}
			if name == "" {
				b := make([]byte, 32)
				_, _ = rand.Read(b)
				name = hex.EncodeToString(b)
				// Docker counts an unnamed volume as anonymous, so prune must too. The
				// label goes without "=", which runtime 1.8.0 would keep in the key.
				cargs = append(cargs, "--label", anonymousVolumeLabel)
			}
			for _, l := range labels {
				cargs = append(cargs, "--label", l)
			}
			for _, o := range opts {
				if k, v, ok := strings.Cut(o, "="); ok && k == "size" {
					cargs = append(cargs, "-s", v)
					continue
				}
				cargs = append(cargs, "--opt", o)
			}
			if _, err := a.eng.Mutate(cmd.Context(), append(cargs, name)...); err != nil {
				return err
			}
			fmt.Fprintln(a.console.Out, name)
			return nil
		},
	}
	create.Flags().StringVarP(&driver, "driver", "d", "local", "Specify volume driver name")
	create.Flags().StringArrayVar(&labels, "label", nil, "Set metadata for a volume")
	create.Flags().StringArrayVarP(&opts, "opt", "o", nil, "Set driver specific options")

	var force bool
	rm := &cobra.Command{
		Use:     "rm [OPTIONS] VOLUME [VOLUME...]",
		Aliases: []string{"remove"},
		Short:   "Remove one or more volumes",
		Args:    cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			_ = force
			return a.each(args, func(name string) error { return a.eng.DeleteVolume(cmd.Context(), name) })
		},
	}
	rm.Flags().BoolVarP(&force, "force", "f", false, "Force the removal of one or more volumes")

	var inspectFormat string
	inspect := &cobra.Command{
		Use:   "inspect [OPTIONS] VOLUME [VOLUME...]",
		Short: "Display detailed information on one or more volumes",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			items, err := a.inspectAny(cmd.Context(), args, "volume")
			if err != nil {
				return err
			}
			return renderInspect(a.console.Out, inspectFormat, items)
		},
	}
	inspect.Flags().StringVarP(&inspectFormat, "format", "f", "", "Format output using a custom template")

	var pruneForce, pruneAll bool
	prune := &cobra.Command{
		Use:   "prune [OPTIONS]",
		Short: "Remove unused local volumes",
		RunE: func(cmd *cobra.Command, args []string) error {
			kind := "anonymous local volumes"
			if pruneAll {
				kind = "local volumes"
			}
			if !pruneForce && !a.confirm("WARNING! This will remove all "+kind+" not used by at least one container.\nAre you sure you want to continue?") {
				return nil
			}
			return a.pruneVolumes(cmd.Context(), pruneAll)
		},
	}
	prune.Flags().BoolVarP(&pruneForce, "force", "f", false, "Do not prompt for confirmation")
	prune.Flags().BoolVarP(&pruneAll, "all", "a", false, "Remove all unused volumes, not just anonymous ones")

	cmd.AddCommand(ls, create, rm, inspect, prune)
	return cmd
}

// pruneVolumes removes volumes no container mounts: the anonymous ones, or with
// all the named ones too. It does not use the runtime's own `volume prune`,
// which through 1.8.0 always removes named volumes as well and has no --all.
func (a *App) pruneVolumes(ctx context.Context, all bool) error {
	vols, err := a.eng.ListVolumes(ctx)
	if err != nil {
		return err
	}
	cs, err := a.eng.ListContainers(ctx, true)
	if err != nil {
		return err
	}
	used := map[string]bool{}
	for _, c := range cs {
		for _, m := range c.Configuration.Mounts {
			if name := mountedVolume(m); name != "" {
				used[name] = true
			}
		}
	}
	var removed []string
	failed := false
	for _, v := range vols {
		_, anonymous := v.Configuration.Labels[anonymousVolumeLabel]
		if used[v.ID] || (!all && !anonymous) {
			continue
		}
		// The runtime refuses to delete a volume that came into use meanwhile.
		if err := a.eng.DeleteVolume(ctx, v.ID); err != nil {
			fmt.Fprintf(a.console.Err, "Error response from daemon: %v\n", err)
			failed = true
			continue
		}
		removed = append(removed, v.ID)
	}
	if len(removed) > 0 {
		fmt.Fprintln(a.console.Out, "Deleted Volumes:")
		fmt.Fprintln(a.console.Out, strings.Join(removed, "\n"))
	}
	if failed {
		return ExitCodeError{Code: 1}
	}
	return nil
}

// mountedVolume is the name of the volume a container mount refers to, or ""
// for bind and tmpfs mounts.
func mountedVolume(mount map[string]any) string {
	kind, _ := mount["type"].(map[string]any)
	vol, _ := kind["volume"].(map[string]any)
	name, _ := vol["name"].(string)
	return name
}

func matchVolume(v engine.Volume, filters map[string][]string) bool {
	for key, values := range filters {
		if key == "label" {
			if !engine.HasLabels(v.Configuration.Labels, values) {
				return false
			}
			continue
		}
		ok := false
		for _, want := range values {
			switch key {
			case "name":
				ok = ok || strings.Contains(v.ID, want)
			case "driver":
				ok = ok || want == "local"
			case "dangling":
				ok = true
			default:
				ok = true
			}
		}
		if !ok {
			return false
		}
	}
	return true
}
