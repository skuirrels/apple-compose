// Package cli defines the apple-compose command tree with Docker Compose's
// command names and flags wherever the runtime can honour them.
package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/compose-spec/compose-go/v2/types"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/skuirrels/apple-compose/internal/compose"
	"github.com/skuirrels/apple-compose/internal/engine"
	"github.com/skuirrels/apple-compose/internal/project"
	"github.com/skuirrels/apple-compose/internal/state"
	"github.com/skuirrels/apple-compose/internal/ui"
)

// globals are the flags shared by every command.
type globals struct {
	files       []string
	projectName string
	projectDir  string
	envFiles    []string
	profiles    []string
	ansi        string
	progress    string
	dryRun      bool
	debug       bool
	parallel    int
	// allResources keeps networks and volumes no service uses.
	allResources  bool
	compatibility bool
}

// CommandPrefix holds the arguments a host binary needs before apple-compose's
// own when the CLI runs embedded, so background processes it spawns reach the
// same command tree. apple-docker sets it to ["compose"].
var CommandPrefix []string

// App wires the command tree together.
type App struct {
	version string
	g       globals
	console *ui.Console
	eng     *engine.Engine
	// env is what the COMPOSE_ settings are read from: the process
	// environment, then the env files.
	env    map[string]string
	remote *project.GitLoader
	root   *cobra.Command
}

// ExitCodeError carries a process exit code out of a command.
type ExitCodeError struct{ Code int }

func (e ExitCodeError) Error() string { return fmt.Sprintf("exit status %d", e.Code) }

// Execute runs the CLI and returns the process exit code.
func Execute(version string, args []string) int {
	app := &App{version: version}
	app.root = app.rootCommand()
	app.root.SetArgs(args)
	if err := app.root.Execute(); err != nil {
		var ec ExitCodeError
		if errors.As(err, &ec) {
			return ec.Code
		}
		if app.console != nil {
			fmt.Fprintln(app.console.Err, app.console.Paint("31", "error:"), err)
		} else {
			fmt.Fprintln(os.Stderr, "error:", err)
		}
		return 1
	}
	return 0
}

// invokedAsPlugin reports whether we were launched by `container compose`.
func invokedAsPlugin() bool {
	base := filepath.Base(os.Args[0])
	return base == "compose"
}

func (a *App) rootCommand() *cobra.Command {
	use := "apple-compose"
	if invokedAsPlugin() {
		use = "container compose"
	}
	root := &cobra.Command{
		Use:           use,
		Short:         "Define and run multi-container applications on Apple's container runtime",
		Long:          "apple-compose reads standard Compose files and runs them on Apple's `container` runtime for macOS, with Docker Compose's commands and flags.",
		SilenceUsage:  true,
		SilenceErrors: true,
		// Global flags live on the root command and are parsed before the
		// subcommand, as Docker Compose does, so `logs -f` and `run -p` can
		// reuse the shorthands that `--file` and `--project-name` take here.
		TraverseChildren: true,
		Version:          a.version,
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			if err := a.applyEnvironment(cmd.Root().Flags()); err != nil {
				return err
			}
			a.console = ui.NewConsole(a.g.ansi)
			a.console.Quiet = a.g.progress == "quiet"
			if truthy(a.env["COMPOSE_STATUS_STDOUT"]) {
				a.console.Err = os.Stdout
			}
			eng, err := engine.New()
			if err != nil {
				// Commands that never touch the runtime must keep working
				// without it, including shell completion generation at
				// package install time.
				if !needsRuntime(cmd) {
					return nil
				}
				return err
			}
			eng.DryRun = a.g.dryRun
			eng.Debug = a.g.debug
			eng.Log = a.console.Err
			a.eng = eng
			return nil
		},
	}
	root.SetVersionTemplate("apple-compose version {{.Version}}\n")
	root.Long += "\n\nGlobal options (--file, --project-name, --profile, ...) go before the subcommand:\n  apple-compose -f compose.yaml -p myapp up -d\n"
	pf := root.Flags()
	pf.StringArrayVarP(&a.g.files, "file", "f", nil, "Compose configuration files")
	pf.StringVarP(&a.g.projectName, "project-name", "p", "", "Project name")
	pf.StringVar(&a.g.projectDir, "project-directory", "", "Specify an alternate working directory (default: the path of the first Compose file)")
	pf.StringArrayVar(&a.g.envFiles, "env-file", nil, "Specify an alternate environment file")
	pf.StringArrayVar(&a.g.profiles, "profile", nil, "Specify a profile to enable")
	pf.StringVar(&a.g.ansi, "ansi", "auto", `Control when to print ANSI control characters ("never"|"always"|"auto")`)
	pf.StringVar(&a.g.progress, "progress", "auto", `Set type of progress output ("quiet" hides it; other values are accepted for compatibility)`)
	pf.BoolVar(&a.g.dryRun, "dry-run", false, "Print the container commands that would run without executing them")
	pf.BoolVar(&a.g.debug, "debug", false, "Print every container command as it runs")
	pf.IntVar(&a.g.parallel, "parallel", 4, "Maximum number of services started concurrently")
	pf.BoolVar(&a.g.allResources, "all-resources", false, "Include all resources, even those not used by services")
	pf.BoolVar(&a.g.compatibility, "compatibility", false, "Name containers and images as Compose v1 did, with underscores")

	root.AddCommand(
		a.upCommand(), a.downCommand(), a.psCommand(), a.logsCommand(),
		a.startCommand(), a.stopCommand(), a.restartCommand(), a.rmCommand(), a.killCommand(),
		a.pauseCommand("pause"), a.pauseCommand("unpause"),
		a.execCommand(), a.runCommand(), a.createCommand(),
		a.pullCommand(), a.pushCommand(), a.buildCommand(), a.imagesCommand(),
		a.configCommand(), a.lsCommand(), a.portCommand(), a.cpCommand(), a.waitCommand(),
		a.topCommand(), a.eventsCommand(), a.versionCommand(), a.pluginCommand(),
		a.watchCommand(), a.superviseCommand(),
		a.attachCommand(), a.commitCommand(), a.exportCommand(), a.scaleCommand(),
		a.statsCommand(), a.volumesCommand(),
	)
	return root
}

// needsRuntime reports whether a command talks to the container runtime.
func needsRuntime(cmd *cobra.Command) bool {
	for c := cmd; c != nil; c = c.Parent() {
		switch c.Name() {
		case "completion", "help", "version", "config", "convert", "plugin":
			return false
		}
	}
	return true
}

// truthy reads a boolean setting as Docker Compose does.
func truthy(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "1", "t", "true", "y", "yes", "on":
		return true
	}
	return false
}

// applyEnvironment fills global options that were not given as flags from
// their COMPOSE_ variables, which may also come from the project's .env.
func (a *App) applyEnvironment(flags *pflag.FlagSet) error {
	if len(a.g.envFiles) == 0 {
		for _, f := range strings.Split(os.Getenv("COMPOSE_ENV_FILES"), ",") {
			if f = strings.TrimSpace(f); f != "" {
				a.g.envFiles = append(a.g.envFiles, f)
			}
		}
	}
	env, err := project.DotEnv(a.g.envFiles, a.g.projectDir)
	if err != nil {
		// Commands that need no project must not fail over its env file;
		// those that load it report the problem themselves.
		env = types.NewMapping(os.Environ())
	}
	a.env = env
	set := func(flag, key string, apply func(string) error) error {
		if v := env[key]; v != "" && !flags.Changed(flag) {
			if err := apply(v); err != nil {
				return fmt.Errorf("%s: %w", key, err)
			}
		}
		return nil
	}
	if err := errors.Join(
		set("ansi", "COMPOSE_ANSI", func(v string) error { a.g.ansi = v; return nil }),
		set("progress", "COMPOSE_PROGRESS", func(v string) error { a.g.progress = v; return nil }),
		set("parallel", "COMPOSE_PARALLEL_LIMIT", func(v string) (err error) { a.g.parallel, err = strconv.Atoi(v); return err }),
		set("compatibility", "COMPOSE_COMPATIBILITY", func(v string) error { a.g.compatibility = truthy(v); return nil }),
	); err != nil {
		return err
	}
	project.Separator = "-"
	if a.g.compatibility {
		project.Separator = "_"
	}
	cache, err := state.GitCacheDir()
	if err != nil {
		return err
	}
	a.remote = &project.GitLoader{Cache: cache}
	return nil
}

// orphanOptions settles what happens to orphan containers from the flag and
// the environment.
func (a *App) orphanOptions(cmd *cobra.Command, remove *bool) (ignore bool, err error) {
	if !cmd.Flags().Changed("remove-orphans") {
		*remove = truthy(a.env["COMPOSE_REMOVE_ORPHANS"])
	}
	ignore = truthy(a.env["COMPOSE_IGNORE_ORPHANS"])
	if ignore && *remove {
		return false, errors.New("COMPOSE_IGNORE_ORPHANS and --remove-orphans cannot be combined")
	}
	return ignore, nil
}

// seconds turns a timeout flag into an option that is nil when not given, so
// that zero can mean zero.
func seconds(cmd *cobra.Command, flag string) *time.Duration {
	if !cmd.Flags().Changed(flag) {
		return nil
	}
	n, _ := cmd.Flags().GetInt(flag)
	d := time.Duration(n) * time.Second
	return &d
}

// confirm asks a yes or no question; no answer is a no.
func (a *App) confirm(question string) (bool, error) {
	fmt.Fprintf(a.console.Err, "%s [y/N] ", question)
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true, nil
	}
	return false, nil
}

// confirmRemote asks before containers are created from compose files that
// came from somewhere else.
func (a *App) confirmRemote(yes bool) error {
	used := a.remote.Used()
	if yes || a.g.dryRun || len(used) == 0 {
		return nil
	}
	a.console.Warn("this project uses remote sources:\n  %s", strings.Join(used, "\n  "))
	ok, err := a.confirm("Do you trust them and want to continue?")
	if err == nil && !ok {
		err = errors.New("cancelled; use --yes to accept remote sources")
	}
	return err
}

// projectOptions describes the project the global flags select.
func (a *App) projectOptions() project.Options {
	return project.Options{
		ConfigPaths: a.g.files,
		ProjectName: a.g.projectName,
		WorkingDir:  a.g.projectDir,
		EnvFiles:    a.g.envFiles,
		Profiles:    a.g.profiles,
		Remote:      a.remote,
	}
}

// loadProject reads the compose project for a command, selecting services
// when the command names some.
func (a *App) loadProject(ctx context.Context, services []string, withDeps bool) (*types.Project, error) {
	p, err := project.Load(ctx, a.projectOptions(), a.version)
	if err != nil {
		return nil, err
	}
	if p, err = project.Select(p, services, withDeps); err != nil {
		return nil, err
	}
	return a.pruneResources(p), nil
}

// pruneResources leaves out networks and volumes that no service uses, unless
// --all-resources keeps them.
func (a *App) pruneResources(p *types.Project) *types.Project {
	if a.g.allResources {
		return p
	}
	return p.WithoutUnnecessaryResources()
}

// loadProjectOrName loads the project, but when no compose file is found and
// a project name was given, returns a bare project so file-less commands such
// as `down -p name` still work. It serves commands that act on what exists, so
// resources no service uses any more are kept.
func (a *App) loadProjectOrName(ctx context.Context, services []string, withDeps bool) (*types.Project, error) {
	p, err := project.Load(ctx, a.projectOptions(), a.version)
	if err == nil {
		return project.Select(p, services, withDeps)
	}
	if a.g.projectName != "" && len(a.g.files) == 0 && isNoComposeFile(err) {
		return &types.Project{Name: a.g.projectName, Services: types.Services{}}, nil
	}
	return nil, err
}

func isNoComposeFile(err error) bool {
	s := err.Error()
	return strings.Contains(s, "no configuration file provided") || strings.Contains(s, "not found")
}

// runner builds a Runner for the project.
func (a *App) runner(p *types.Project) *compose.Runner {
	r := compose.New(a.eng, p, a.console, a.version)
	r.SupervisorPrefix = CommandPrefix
	r.Remote = a.remote
	for _, f := range a.g.envFiles {
		// The supervisor runs from the state directory, so relative env
		// file paths must be anchored to this invocation's directory.
		if abs, err := filepath.Abs(f); err == nil {
			f = abs
		}
		r.SupervisorFlags = append(r.SupervisorFlags, "--env-file", f)
	}
	for _, pr := range a.g.profiles {
		r.SupervisorFlags = append(r.SupervisorFlags, "--profile", pr)
	}
	if a.g.compatibility {
		r.SupervisorFlags = append(r.SupervisorFlags, "--compatibility")
	}
	return r
}

func exit(code int) error {
	if code == 0 {
		return nil
	}
	return ExitCodeError{Code: code}
}
