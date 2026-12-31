package cli

import (
	"errors"
	"fmt"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"
	"github.com/spf13/cobra"

	"github.com/skuirrels/apple-compose/internal/compose"
)

func (a *App) pullCommand() *cobra.Command {
	var quiet, ignoreBuildable, includeDeps, ignoreFailures bool
	var policy string
	cmd := &cobra.Command{
		Use:   "pull [OPTIONS] [SERVICE...]",
		Short: "Pull service images",
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := a.loadProject(cmd.Context(), args, includeDeps)
			if err != nil {
				return err
			}
			if err := a.eng.CheckRunning(cmd.Context()); err != nil {
				return err
			}
			r := a.runner(p)
			var failed []error
			var mustBuild []string
			for _, name := range p.ServiceNames() {
				s, _ := p.GetService(name)
				buildable := s.Build != nil
				if buildable && (ignoreBuildable || s.Image == "") {
					continue
				}
				if s.Image == "" {
					continue
				}
				pull := compose.PullAlways
				if policy == "missing" {
					pull = compose.PullMissing
				}
				// Its image is wanted from the registry, not from a build.
				s.Build = nil
				if err := r.EnsureImage(cmd.Context(), s, compose.ImageOptions{Pull: pull, Quiet: quiet}); err != nil {
					// As in Docker, an image that can be built does not keep
					// the others from being pulled.
					switch {
					case buildable:
						mustBuild = append(mustBuild, name)
						failed = append(failed, err)
					case ignoreFailures:
						a.console.Warn("%v", err)
					default:
						return err
					}
				}
			}
			if len(mustBuild) > 0 {
				a.console.Warn("some service images could not be pulled and must be built: `build %s`", strings.Join(mustBuild, " "))
			}
			if ignoreFailures {
				return nil
			}
			return errors.Join(failed...)
		},
	}
	f := cmd.Flags()
	f.BoolVarP(&quiet, "quiet", "q", false, "Pull without printing progress information")
	f.BoolVar(&ignoreBuildable, "ignore-buildable", false, "Ignore images that can be built")
	f.BoolVar(&includeDeps, "include-deps", false, "Also pull services declared as dependencies")
	f.BoolVar(&ignoreFailures, "ignore-pull-failures", false, "Pull what it can and ignores images with pull failures")
	f.StringVar(&policy, "policy", "always", `Apply pull policy ("missing"|"always")`)
	return cmd
}

func (a *App) pushCommand() *cobra.Command {
	var ignoreFailures, ignoreMissing, includeDeps, quiet bool
	cmd := &cobra.Command{
		Use:   "push [OPTIONS] [SERVICE...]",
		Short: "Push service images",
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := a.loadProject(cmd.Context(), args, includeDeps)
			if err != nil {
				return err
			}
			if err := a.eng.CheckRunning(cmd.Context()); err != nil {
				return err
			}
			r := a.runner(p)
			for _, name := range p.ServiceNames() {
				s, _ := p.GetService(name)
				if err := r.PushService(cmd.Context(), s, quiet, ignoreMissing); err != nil {
					if ignoreFailures {
						a.console.Warn("%v", err)
						continue
					}
					return err
				}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&ignoreFailures, "ignore-push-failures", false, "Push what it can and ignores images with push failures")
	cmd.Flags().BoolVar(&ignoreMissing, "ignore-missing", false, "Skip images that are not available locally")
	cmd.Flags().BoolVar(&includeDeps, "include-deps", false, "Also push images of services declared as dependencies")
	cmd.Flags().BoolVarP(&quiet, "quiet", "q", false, "Push without printing progress information")
	return cmd
}

func (a *App) buildCommand() *cobra.Command {
	var o compose.ImageOptions
	var buildArgs []string
	var withDeps, push, check, print bool
	var memory, ssh, builder, provenance, sbom string
	cmd := &cobra.Command{
		Use:   "build [OPTIONS] [SERVICE...]",
		Short: "Build or rebuild services",
		RunE: func(cmd *cobra.Command, args []string) error {
			// Building anyway would do the opposite of what was asked.
			if check {
				return fmt.Errorf("--check is not supported: the container runtime cannot check a build without running it")
			}
			if print {
				return fmt.Errorf("--print is not supported: builds do not go through bake")
			}
			if ssh != "" && ssh != "default" {
				return fmt.Errorf("--ssh %s is not supported: the container runtime only forwards the default agent", ssh)
			}
			o.SSH = ssh != ""
			if memory != "" {
				m, err := compose.BuildMemory(memory)
				if err != nil {
					return fmt.Errorf("--memory: %w", err)
				}
				o.Memory = m
			}
			for _, f := range []struct{ name, value string }{{"builder", builder}, {"provenance", provenance}, {"sbom", sbom}} {
				if f.value != "" && f.value != "false" {
					a.console.Warn("--%s is ignored: the container runtime has no such option", f.name)
				}
			}
			p, err := a.loadProject(cmd.Context(), args, withDeps)
			if err != nil {
				return err
			}
			if err := a.eng.CheckRunning(cmd.Context()); err != nil {
				return err
			}
			r := a.runner(p)
			var built []types.ServiceConfig
			for _, name := range p.ServicesWithBuild() {
				s, _ := p.GetService(name)
				if len(args) > 0 && !containsArg(args, name) && !withDeps {
					continue
				}
				for _, kv := range buildArgs {
					k, v, _ := strings.Cut(kv, "=")
					if s.Build.Args == nil {
						s.Build.Args = map[string]*string{}
					}
					val := v
					s.Build.Args[k] = &val
				}
				if err := r.BuildService(cmd.Context(), s, o); err != nil {
					return err
				}
				built = append(built, s)
			}
			if len(built) == 0 && len(args) > 0 {
				return fmt.Errorf("no service selected has a build section")
			}
			// Pushing waits for every build, so a broken one publishes nothing.
			if push {
				for _, s := range built {
					if err := r.PushService(cmd.Context(), s, o.Quiet, false); err != nil {
						return err
					}
				}
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringArrayVar(&buildArgs, "build-arg", nil, "Set build-time variables for services")
	f.BoolVar(&o.NoCache, "no-cache", false, "Do not use cache when building the image")
	f.BoolVar(&o.PullBuild, "pull", false, "Always attempt to pull a newer version of the image")
	f.BoolVarP(&o.Quiet, "quiet", "q", false, "Suppress the build output")
	f.BoolVar(&withDeps, "with-dependencies", false, "Also build dependencies (transitively)")
	f.String("progress", "auto", "Accepted for compatibility")
	_ = f.MarkHidden("progress")
	f.BoolVar(&push, "push", false, "Push service images")
	f.StringVarP(&memory, "memory", "m", "", "Set memory limit for the build container")
	f.StringVar(&ssh, "ssh", "", `Forward the SSH agent to the build (only "default")`)
	f.StringVar(&builder, "builder", "", "Accepted for compatibility: there is one builder")
	f.StringVar(&provenance, "provenance", "", "Accepted for compatibility: attestations are not supported")
	f.StringVar(&sbom, "sbom", "", "Accepted for compatibility: attestations are not supported")
	f.BoolVar(&check, "check", false, "Not supported by the container runtime")
	_ = f.MarkHidden("check")
	f.BoolVar(&print, "print", false, "Not supported")
	_ = f.MarkHidden("print")
	return cmd
}

func (a *App) imagesCommand() *cobra.Command {
	var quiet bool
	var format string
	cmd := &cobra.Command{
		Use:   "images [OPTIONS] [SERVICE...]",
		Short: "List images used by the created containers",
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := a.loadProjectOrName(cmd.Context(), nil, false)
			if err != nil {
				return err
			}
			return a.runner(p).Images(cmd.Context(), args, quiet, format)
		},
	}
	cmd.Flags().BoolVarP(&quiet, "quiet", "q", false, "Only display IDs")
	cmd.Flags().StringVar(&format, "format", "table", `Format the output ("table"|"json")`)
	return cmd
}

func containsArg(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
