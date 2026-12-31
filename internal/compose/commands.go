package compose

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/skuirrels/apple-compose/internal/engine"
	"github.com/skuirrels/apple-compose/internal/project"
	"github.com/skuirrels/apple-compose/internal/state"
	"github.com/skuirrels/apple-compose/internal/ui"
)

// Attach shows a running service's output until it stops. The runtime attaches
// input only when it starts a container, so nothing can be sent to it.
func (r *Runner) Attach(ctx context.Context, service string, index int) (int, error) {
	c, err := r.findContainer(ctx, service, index, false)
	if err != nil {
		return 1, err
	}
	if !c.Running() {
		return 1, fmt.Errorf("container %s is not running", c.ID)
	}
	began := time.Now()
	r.followFrom(ctx, c.ID, r.Console.Out, 0)
	// An exit code recorded earlier belongs to a previous run.
	if dir, err := state.ProjectDir(r.Project.Name); err == nil {
		if st, err := os.Stat(filepath.Join(dir, "exit", c.ID)); err == nil && st.ModTime().After(began) {
			code, _ := r.recordedExit(c.ID)
			return code, nil
		}
	}
	return 0, nil
}

// Commit saves a service container as an image.
func (r *Runner) Commit(ctx context.Context, service string, index int, ref string) error {
	c, err := r.findContainer(ctx, service, index, true)
	if err != nil {
		return err
	}
	if err := r.Engine.Commit(ctx, c.ID, ref); err != nil {
		return err
	}
	r.Console.Step("Image", ref, "Committed")
	return nil
}

// Export writes a service container's filesystem as a tar archive.
func (r *Runner) Export(ctx context.Context, service string, index int, output string) error {
	if output == "" && ui.IsTerminal(r.Console.Out) {
		return errors.New("refusing to write an archive to a terminal; use --output or redirect it")
	}
	c, err := r.findContainer(ctx, service, index, true)
	if err != nil {
		return err
	}
	return r.Engine.Export(ctx, c.ID, output, r.Console.Out, os.Stderr)
}

// VolumeRow is one volume in the shape of Docker's `volumes --format`.
type VolumeRow struct {
	Driver     string
	Labels     string
	Mountpoint string
	Name       string
	Scope      string
}

// Volumes lists the project's volumes, or those the given services mount.
func (r *Runner) Volumes(ctx context.Context, services []string, quiet bool, format string) error {
	vols, err := r.Engine.ListVolumes(ctx)
	if err != nil {
		return err
	}
	mounted := map[string]bool{}
	for _, name := range services {
		s, err := r.Project.GetService(name)
		if err != nil {
			return err
		}
		for _, v := range s.Volumes {
			if v.Type != "volume" || v.Source == "" {
				continue
			}
			if n, err := project.VolumeName(r.Project, v.Source); err == nil {
				mounted[n] = true
			}
		}
	}
	var items []any
	for _, v := range vols {
		if v.Label(project.LabelProject) != r.Project.Name || len(services) > 0 && !mounted[v.ID] {
			continue
		}
		if quiet {
			fmt.Fprintln(r.Console.Out, v.ID)
			continue
		}
		var labels []string
		for _, k := range slices.Sorted(maps.Keys(v.Configuration.Labels)) {
			labels = append(labels, k+"="+v.Configuration.Labels[k])
		}
		items = append(items, VolumeRow{Driver: v.Configuration.Driver, Labels: strings.Join(labels, ","), Mountpoint: v.Configuration.Source, Name: v.ID, Scope: "local"})
	}
	if quiet {
		return nil
	}
	return ui.Render(r.Console.Out, format, items, []string{"DRIVER", "VOLUME NAME"}, func(it any) []string {
		v := it.(VolumeRow)
		return []string{v.Driver, v.Name}
	})
}

// StatsOptions configure Stats.
type StatsOptions struct {
	Service     string
	NoStream    bool
	Format      string
	AllProjects bool
}

// StatsRow is one container in the shape of Docker's `stats --format`.
type StatsRow struct {
	BlockIO   string
	CPUPerc   string
	Container string
	ID        string
	MemPerc   string
	MemUsage  string
	Name      string
	NetIO     string
	PIDs      string
}

// Stats shows the resource usage of running containers.
func (r *Runner) Stats(ctx context.Context, o StatsOptions) error {
	var cs []engine.Container
	var err error
	if o.AllProjects {
		cs, err = r.Engine.ListContainers(ctx, false, project.LabelProject)
	} else if cs, err = r.containers(ctx, false); err == nil && o.Service != "" {
		cs = serviceContainers(cs, []string{o.Service}, false)
	}
	if err != nil {
		return err
	}
	cs = slices.DeleteFunc(cs, func(c engine.Container) bool { return !c.Running() })
	if len(cs) == 0 {
		// Without a name the runtime would show every container there is.
		return errors.New("no running containers")
	}
	args := append([]string{"stats"}, ids(cs)...)
	if o.Format == "" || o.Format == "table" {
		if o.NoStream {
			args = append(args, "--no-stream")
		}
		code, err := r.Engine.Run(ctx, nil, r.Console.Out, os.Stderr, args...)
		if err == nil && code != 0 && ctx.Err() == nil {
			err = fmt.Errorf("container stats exited with status %d", code)
		}
		return err
	}
	for {
		if err := r.statsOnce(ctx, r.Console.Out, o.Format, args); err != nil || o.NoStream {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Second):
		}
	}
}

func (r *Runner) statsOnce(ctx context.Context, w io.Writer, format string, args []string) error {
	var raw []struct {
		ID         string      `json:"id"`
		CPU        json.Number `json:"cpuUtilization"`
		MemUsage   int64       `json:"memoryUsageBytes"`
		MemLimit   int64       `json:"memoryLimitBytes"`
		NetRx      int64       `json:"networkRxBytes"`
		NetTx      int64       `json:"networkTxBytes"`
		BlockRead  int64       `json:"blockReadBytes"`
		BlockWrite int64       `json:"blockWriteBytes"`
		Processes  int         `json:"numProcesses"`
	}
	if err := r.Engine.JSON(ctx, &raw, append(slices.Clone(args), "--no-stream", "--format", "json")...); err != nil {
		return err
	}
	var items []any
	for _, s := range raw {
		cpu, _ := s.CPU.Float64()
		mem := 0.0
		if s.MemLimit > 0 {
			mem = float64(s.MemUsage) / float64(s.MemLimit) * 100
		}
		items = append(items, StatsRow{
			BlockIO: humanBytes(s.BlockRead) + " / " + humanBytes(s.BlockWrite), CPUPerc: fmt.Sprintf("%.2f%%", cpu),
			Container: s.ID, ID: s.ID, Name: s.ID, MemPerc: fmt.Sprintf("%.2f%%", mem),
			MemUsage: humanBytes(s.MemUsage) + " / " + humanBytes(s.MemLimit),
			NetIO:    humanBytes(s.NetRx) + " / " + humanBytes(s.NetTx), PIDs: strconv.Itoa(s.Processes),
		})
	}
	return ui.Render(w, format, items, nil, nil)
}
