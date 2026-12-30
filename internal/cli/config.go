package cli

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"sort"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"
	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v4"

	"github.com/skuirrels/apple-compose/internal/compose"
	"github.com/skuirrels/apple-compose/internal/project"
)

func (a *App) configCommand() *cobra.Command {
	var (
		format                                       string
		services, volumes, networks, profiles, imgs  bool
		hash, output                                 string
		quiet, noInterpolate, noNormalize, noConsist bool
	)
	cmd := &cobra.Command{
		Use:     "config [OPTIONS] [SERVICE...]",
		Aliases: []string{"convert"},
		Short:   "Parse, resolve and render compose file in canonical format",
		RunE: func(cmd *cobra.Command, args []string) error {
			// Everything but the listings below renders the whole file, and
			// --services needs only its keys, so neither has to resolve it.
			opts := a.projectOptions()
			opts.NoInterpolate = noInterpolate
			listing := volumes || networks || profiles || imgs || hash != ""
			var p *types.Project
			var model map[string]any
			var err error
			if noInterpolate && (quiet || services || !listing) {
				model, err = project.LoadModel(cmd.Context(), opts)
			} else if p, err = project.Load(cmd.Context(), opts, a.version); err == nil {
				p, err = project.Select(p, args, true)
			}
			if err != nil {
				return err
			}
			if model != nil && len(args) > 0 {
				a.console.Warn("--no-interpolate renders the whole file; the services named are ignored")
			}
			out := os.Stdout
			if output != "" {
				f, err := os.Create(output)
				if err != nil {
					return err
				}
				defer f.Close()
				out = f
			}
			switch {
			case quiet:
				return nil
			case services && model != nil:
				svcs, _ := model["services"].(map[string]any)
				for _, s := range slices.Sorted(maps.Keys(svcs)) {
					fmt.Fprintln(out, s)
				}
			case services:
				for _, s := range p.ServiceNames() {
					fmt.Fprintln(out, s)
				}
			case volumes:
				for _, v := range p.VolumeNames() {
					fmt.Fprintln(out, v)
				}
			case networks:
				for _, n := range p.NetworkNames() {
					fmt.Fprintln(out, n)
				}
			case profiles:
				set := map[string]bool{}
				for _, s := range p.AllServices() {
					for _, pr := range s.Profiles {
						set[pr] = true
					}
				}
				names := make([]string, 0, len(set))
				for n := range set {
					names = append(names, n)
				}
				sort.Strings(names)
				for _, n := range names {
					fmt.Fprintln(out, n)
				}
			case imgs:
				for _, name := range p.ServiceNames() {
					s, _ := p.GetService(name)
					fmt.Fprintln(out, project.ImageName(p, s))
				}
			case hash != "":
				for _, name := range p.ServiceNames() {
					if hash != "*" && !containsArg(strings.Split(hash, ","), name) {
						continue
					}
					s, _ := p.GetService(name)
					h, err := compose.ServiceHash(s)
					if err != nil {
						return err
					}
					fmt.Fprintf(out, "%s %s\n", name, h)
				}
			case model != nil && format == "json":
				enc := json.NewEncoder(out)
				enc.SetIndent("", "  ")
				return enc.Encode(model)
			case model != nil:
				enc := yaml.NewEncoder(out)
				enc.SetIndent(2)
				if err := enc.Encode(model); err != nil {
					return err
				}
				return enc.Close()
			case format == "json":
				b, err := p.MarshalJSON()
				if err != nil {
					return err
				}
				var buf map[string]any
				_ = json.Unmarshal(b, &buf)
				enc := json.NewEncoder(out)
				enc.SetIndent("", "  ")
				return enc.Encode(buf)
			default:
				b, err := p.MarshalYAML()
				if err != nil {
					return err
				}
				_, err = out.Write(b)
				return err
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&format, "format", "yaml", `Format the output ("yaml"|"json")`)
	f.BoolVar(&services, "services", false, "Print the service names, one per line")
	f.BoolVar(&volumes, "volumes", false, "Print the volume names, one per line")
	f.BoolVar(&networks, "networks", false, "Print the network names, one per line")
	f.BoolVar(&profiles, "profiles", false, "Print the profile names, one per line")
	f.BoolVar(&imgs, "images", false, "Print the image names, one per line")
	f.StringVar(&hash, "hash", "", `Print the service config hash, one per line. Set "service1,service2" or "*"`)
	f.StringVarP(&output, "output", "o", "", "Save to file (default to stdout)")
	f.BoolVarP(&quiet, "quiet", "q", false, "Only validate the configuration, don't print anything")
	f.BoolVar(&noInterpolate, "no-interpolate", false, "Don't interpolate environment variables")
	f.BoolVar(&noNormalize, "no-normalize", false, "Accepted for compatibility")
	f.BoolVar(&noConsist, "no-consistency", false, "Accepted for compatibility")
	_ = f.MarkHidden("no-normalize")
	_ = f.MarkHidden("no-consistency")
	return cmd
}
