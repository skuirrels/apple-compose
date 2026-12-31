package cli

import (
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/skuirrels/apple-compose/internal/compose"
	"github.com/skuirrels/apple-compose/internal/ui"
)

func (a *App) startCommand() *cobra.Command {
	var wait bool
	var waitTimeout int
	cmd := &cobra.Command{
		Use:   "start [SERVICE...]",
		Short: "Start services",
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := a.loadProjectOrName(cmd.Context(), nil, false)
			if err != nil {
				return err
			}
			r := a.runner(p)
			if err := r.Start(cmd.Context(), args); err != nil || !wait {
				return err
			}
			return r.WaitHealthy(cmd.Context(), args, time.Duration(waitTimeout)*time.Second)
		},
	}
	cmd.Flags().BoolVar(&wait, "wait", false, "Wait for services to be running|healthy")
	cmd.Flags().IntVar(&waitTimeout, "wait-timeout", 0, "Maximum duration in seconds to wait for the services to be running|healthy")
	return cmd
}

func (a *App) stopCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "stop [OPTIONS] [SERVICE...]",
		Short: "Stop services",
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := a.loadProjectOrName(cmd.Context(), nil, false)
			if err != nil {
				return err
			}
			return a.runner(p).Stop(cmd.Context(), args, seconds(cmd, "timeout"))
		},
	}
	cmd.Flags().IntP("timeout", "t", 0, "Specify a shutdown timeout in seconds")
	return cmd
}

func (a *App) restartCommand() *cobra.Command {
	var noDeps bool
	cmd := &cobra.Command{
		Use:   "restart [OPTIONS] [SERVICE...]",
		Short: "Restart service containers",
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := a.loadProjectOrName(cmd.Context(), nil, false)
			if err != nil {
				return err
			}
			return a.runner(p).Restart(cmd.Context(), args, seconds(cmd, "timeout"), noDeps)
		},
	}
	cmd.Flags().IntP("timeout", "t", 0, "Specify a shutdown timeout in seconds")
	cmd.Flags().BoolVar(&noDeps, "no-deps", false, "Don't restart dependent services")
	return cmd
}

func (a *App) rmCommand() *cobra.Command {
	var stop, volumes, force bool
	cmd := &cobra.Command{
		Use:   "rm [OPTIONS] [SERVICE...]",
		Short: "Removes stopped service containers",
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := a.loadProjectOrName(cmd.Context(), nil, false)
			if err != nil {
				return err
			}
			o := compose.RmOptions{Stop: stop, Volumes: volumes}
			if !force && !a.g.dryRun {
				o.Confirm = func(names []string) (bool, error) {
					return a.confirm(fmt.Sprintf("Going to remove %s\nAre you sure?", strings.Join(names, ", ")))
				}
			}
			return a.runner(p).Rm(cmd.Context(), args, o)
		},
	}
	cmd.Flags().BoolVarP(&force, "force", "f", false, "Don't ask to confirm removal")
	cmd.Flags().BoolVarP(&stop, "stop", "s", false, "Stop the containers, if required, before removing")
	cmd.Flags().BoolVarP(&volumes, "volumes", "v", false, "Remove any anonymous volumes attached to containers")
	return cmd
}

func (a *App) killCommand() *cobra.Command {
	var signal string
	var removeOrphans bool
	cmd := &cobra.Command{
		Use:   "kill [OPTIONS] [SERVICE...]",
		Short: "Force stop service containers",
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := a.loadProjectOrName(cmd.Context(), nil, false)
			if err != nil {
				return err
			}
			if !cmd.Flags().Changed("remove-orphans") {
				removeOrphans = truthy(a.env["COMPOSE_REMOVE_ORPHANS"])
			}
			return a.runner(p).Kill(cmd.Context(), args, signal, removeOrphans)
		},
	}
	cmd.Flags().StringVarP(&signal, "signal", "s", "SIGKILL", "SIGNAL to send to the container")
	cmd.Flags().BoolVar(&removeOrphans, "remove-orphans", false, "Also kill containers for services not defined in the Compose file")
	return cmd
}

func (a *App) pauseCommand(name string) *cobra.Command {
	return &cobra.Command{
		Use:   name + " [SERVICE...]",
		Short: fmt.Sprintf("%s services (not supported by the container runtime)", ui.Capitalise(name)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return fmt.Errorf("`%s` is not supported: the container runtime cannot freeze a container's VM", name)
		},
	}
}
