package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/compose-spec/compose-go/v2/template"
	"github.com/compose-spec/compose-go/v2/types"
	"github.com/distribution/reference"
	digest "github.com/opencontainers/go-digest"
	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v4"

	"github.com/skuirrels/apple-compose/internal/compose"
	"github.com/skuirrels/apple-compose/internal/engine"
	"github.com/skuirrels/apple-compose/internal/project"
	"github.com/skuirrels/apple-compose/internal/ui"
)

func (a *App) configCommand() *cobra.Command {
	var (
		format                                       string
		services, volumes, networks, profiles, imgs  bool
		hash, output                                 string
		quiet, noInterpolate, noNormalize, noConsist bool
		noPaths, noEnv, environment, variables       bool
		models, resolveDigests, lockDigests          bool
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
			opts.NoNormalize, opts.NoConsistency = noNormalize, noConsist
			opts.NoPathResolution, opts.NoEnvResolution = noPaths, noEnv
			listing := volumes || networks || profiles || imgs || models || resolveDigests || lockDigests || hash != ""
			// The hash covers env_file, as it does for `up`.
			opts.DiscardEnvFiles = !noEnv && hash == ""
			var p *types.Project
			var model map[string]any
			var err error
			switch {
			case environment:
				env, err := project.Environment(opts)
				if err != nil {
					return err
				}
				return writeTo(output, func(out io.Writer) error {
					for _, k := range slices.Sorted(maps.Keys(env)) {
						fmt.Fprintf(out, "%s=%s\n", k, env[k])
					}
					return nil
				})
			case variables:
				model, err := project.LoadModel(cmd.Context(), opts)
				if err != nil {
					return err
				}
				return writeTo(output, func(out io.Writer) error { return printVariables(out, model, format) })
			}
			if noInterpolate && (quiet || services || !listing) {
				model, err = project.LoadModel(cmd.Context(), opts)
			} else if p, err = project.Load(cmd.Context(), opts, a.version); err == nil {
				p, err = project.Select(p, args, true)
			}
			if err != nil {
				return err
			}
			if p != nil {
				p = a.pruneResources(p)
			}
			if resolveDigests || lockDigests {
				if p, err = p.WithImagesResolved(a.localDigest(cmd.Context())); err != nil {
					return err
				}
			}
			if lockDigests {
				p = imagesOnly(p)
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
			case models:
				for _, m := range slices.Sorted(maps.Keys(p.Models)) {
					if name := p.Models[m].Model; name != "" {
						fmt.Fprintln(out, name)
					}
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
	f.BoolVar(&noNormalize, "no-normalize", false, "Don't normalize compose model")
	f.BoolVar(&noConsist, "no-consistency", false, "Don't check model consistency - warning: may produce invalid Compose output")
	f.BoolVar(&noPaths, "no-path-resolution", false, "Don't resolve file paths")
	f.BoolVar(&noEnv, "no-env-resolution", false, "Don't resolve service env files")
	f.BoolVar(&environment, "environment", false, "Print environment used for interpolation")
	f.BoolVar(&variables, "variables", false, "Print model variables and default values")
	f.BoolVar(&models, "models", false, "Print the model names, one per line")
	f.BoolVar(&resolveDigests, "resolve-image-digests", false, "Pin image tags to the digests of the local images")
	f.BoolVar(&lockDigests, "lock-image-digests", false, "Produces an override file with the digests of the local images")
	return cmd
}

// writeTo runs write on the file at path, or on stdout when it is empty.
func writeTo(path string, write func(io.Writer) error) error {
	if path == "" {
		return write(os.Stdout)
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if err := write(f); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// printVariables lists the variables a compose file refers to.
func printVariables(out io.Writer, model map[string]any, format string) error {
	vars := template.ExtractVariables(model, template.DefaultPattern)
	if format == "json" {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(vars)
	}
	var rows [][]string
	for _, name := range slices.Sorted(maps.Keys(vars)) {
		v := vars[name]
		rows = append(rows, []string{name, strconv.FormatBool(v.Required), v.DefaultValue, v.PresenceValue})
	}
	ui.Table(out, []string{"NAME", "REQUIRED", "DEFAULT VALUE", "ALTERNATE VALUE"}, rows)
	return nil
}

// localDigest resolves image names to the digests of the images already here.
// The runtime cannot ask a registry for a digest without pulling.
func (a *App) localDigest(ctx context.Context) func(reference.Named) (digest.Digest, error) {
	return func(named reference.Named) (digest.Digest, error) {
		if a.eng == nil {
			return "", errors.New("resolving image digests needs the container runtime, which was not found")
		}
		img, err := a.eng.InspectImage(ctx, named.String())
		if errors.Is(err, engine.ErrNotFound) {
			return "", fmt.Errorf("image %s is not available locally, so its digest is unknown; pull it first", reference.FamiliarString(named))
		}
		if err != nil {
			return "", err
		}
		return digest.Parse(img.Configuration.Descriptor.Digest)
	}
}

// imagesOnly reduces a project to its services' images.
func imagesOnly(p *types.Project) *types.Project {
	out := &types.Project{Services: types.Services{}}
	for name, s := range p.Services {
		if s.Image != "" {
			out.Services[name] = types.ServiceConfig{Name: name, Image: s.Image}
		}
	}
	return out
}
