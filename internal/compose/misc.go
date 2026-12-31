package compose

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/skuirrels/apple-compose/internal/engine"
	"github.com/skuirrels/apple-compose/internal/project"
	"github.com/skuirrels/apple-compose/internal/ui"
)

// Start starts existing stopped containers for the given services.
func (r *Runner) Start(ctx context.Context, services []string) error {
	cs, err := r.containers(ctx, true)
	if err != nil {
		return err
	}
	cs = orderContainers(r.Project, serviceContainers(cs, services, false), false)
	if len(cs) == 0 {
		return fmt.Errorf("no containers to start; run `up` first")
	}
	for _, c := range cs {
		if c.Running() {
			r.Console.Step("Container", c.ID, "Running")
			continue
		}
		clearStopped(r.Project.Name, []string{c.ID})
		if err := r.Engine.Start(ctx, c.ID); err != nil {
			r.Console.Fail("Container", c.ID, "Starting", err)
			return err
		}
		started, err := r.waitRunning(ctx, c.ID, 2*time.Minute)
		if err != nil {
			return err
		}
		if s, err := r.Project.GetService(c.Label(project.LabelService)); err == nil {
			r.warnDetachedStdin(s)
			if started.Running() {
				if err := r.runHooks(ctx, c.ID, "post_start", s.PostStart); err != nil {
					return err
				}
			}
		}
		r.Console.Step("Container", c.ID, "Started")
		if err := r.RefreshHosts(ctx); err != nil {
			return err
		}
	}
	return r.EnsureSupervisor(ctx)
}

// WaitHealthy blocks until the given services, or all of them, are running and
// healthy.
func (r *Runner) WaitHealthy(ctx context.Context, services []string, timeout time.Duration) error {
	return r.waitAllHealthy(ctx, services, timeout)
}

// Stop stops running containers for the given services.
func (r *Runner) Stop(ctx context.Context, services []string, timeout *time.Duration) error {
	cs, err := r.containers(ctx, false)
	if err != nil {
		return err
	}
	cs = orderContainers(r.Project, serviceContainers(cs, services, false), true)
	return r.stopContainers(ctx, cs, timeout)
}

// Restart stops and starts containers for the given services, along with
// those that depend on them with `restart: true`.
func (r *Runner) Restart(ctx context.Context, services []string, timeout *time.Duration, noDeps bool) error {
	if !noDeps && len(services) > 0 {
		set := map[string]bool{}
		var add func(string)
		add = func(name string) {
			if set[name] {
				return
			}
			set[name] = true
			for _, s := range r.Project.Services {
				if d, ok := s.DependsOn[name]; ok && d.Restart {
					add(s.Name)
				}
			}
		}
		for _, s := range services {
			add(s)
		}
		services = slices.Sorted(maps.Keys(set))
	}
	if err := r.Stop(ctx, services, timeout); err != nil {
		return err
	}
	return r.Start(ctx, services)
}

// RmOptions configure Rm.
type RmOptions struct {
	Stop bool
	// Volumes removes the containers' anonymous volumes too.
	Volumes bool
	// Confirm is asked before anything is removed; nil goes ahead.
	Confirm func(names []string) (bool, error)
}

// Rm removes stopped containers; with Stop, running ones are stopped first.
// Without it a running container is never removed.
func (r *Runner) Rm(ctx context.Context, services []string, o RmOptions) error {
	cs, err := r.containers(ctx, true)
	if err != nil {
		return err
	}
	cs = orderContainers(r.Project, serviceContainers(cs, services, false), true)
	if o.Stop {
		if err := r.stopContainers(ctx, cs, nil); err != nil {
			return err
		}
	}
	var targets []engine.Container
	for _, c := range cs {
		if c.Running() && !o.Stop {
			r.Console.Warn("container %s is running and was not removed; use --stop to stop it first", c.ID)
			continue
		}
		targets = append(targets, c)
	}
	if len(targets) == 0 {
		r.Console.Info("No stopped containers")
		return nil
	}
	if o.Confirm != nil {
		if ok, err := o.Confirm(ids(targets)); err != nil || !ok {
			return err
		}
	}
	if err := r.removeContainers(ctx, targets, true); err != nil {
		return err
	}
	if o.Volumes {
		return r.removeAnonymousVolumes(ctx, targets)
	}
	return nil
}

// Kill signals running containers, and those of services that have left the
// project when orphans is set.
func (r *Runner) Kill(ctx context.Context, services []string, signal string, orphans bool) error {
	cs, err := r.containers(ctx, false)
	if err != nil {
		return err
	}
	cs = serviceContainers(cs, services, false)
	if known := r.Project.AllServices(); !orphans && len(known) > 0 {
		cs = slices.DeleteFunc(cs, func(c engine.Container) bool {
			_, ok := known[c.Label(project.LabelService)]
			return !ok
		})
	}
	if err := r.Engine.Kill(ctx, ids(cs), signal); err != nil {
		return err
	}
	if !r.Engine.DryRun {
		markStopped(r.Project.Name, ids(cs))
	}
	for _, c := range cs {
		r.Console.Step("Container", c.ID, "Killed")
	}
	return nil
}

// Port prints the host binding of a container port.
func (r *Runner) Port(ctx context.Context, service string, index int, port int, protocol string) (string, error) {
	c, err := r.findContainer(ctx, service, index, true)
	if err != nil {
		return "", err
	}
	if protocol == "" {
		protocol = "tcp"
	}
	for _, p := range c.Configuration.PublishedPorts {
		if p.ContainerPort == port && strings.EqualFold(p.Proto, protocol) {
			addr := p.HostAddress
			if addr == "" {
				addr = "0.0.0.0"
			}
			return fmt.Sprintf("%s:%d", addr, p.HostPort), nil
		}
	}
	return "", fmt.Errorf("no published port %d/%s for service %s", port, protocol, service)
}

// Wait blocks until the given services' containers stop and returns the
// first non-zero recorded exit code, or zero.
func (r *Runner) Wait(ctx context.Context, services []string, downProject bool) (int, error) {
	code := 0
	for {
		cs, err := r.containers(ctx, true)
		if err != nil {
			return 1, err
		}
		cs = serviceContainers(cs, services, false)
		running := false
		for _, c := range cs {
			if c.Running() {
				running = true
				break
			}
		}
		if !running {
			for _, c := range cs {
				if ec, ok := r.recordedExit(c.ID); ok && ec != 0 && code == 0 {
					code = ec
				}
				recorded, _ := r.recordedExit(c.ID)
				fmt.Fprintf(r.Console.Out, "container %q exited with status code %d\n", c.ID, recorded)
			}
			break
		}
		select {
		case <-ctx.Done():
			return 1, ctx.Err()
		case <-time.After(time.Second):
		}
	}
	if downProject {
		if err := r.Down(ctx, DownOptions{}); err != nil {
			return 1, err
		}
	}
	return code, nil
}

// Images lists the images used by the project's containers.
func (r *Runner) Images(ctx context.Context, services []string, quiet bool, format string) error {
	cs, err := r.containers(ctx, true)
	if err != nil {
		return err
	}
	cs = serviceContainers(cs, services, false)
	imgs, err := r.Engine.ListImages(ctx)
	if err != nil {
		return err
	}
	byName := map[string]engine.Image{}
	for _, img := range imgs {
		byName[img.Name()] = img
	}
	type row struct {
		Container  string `json:"ContainerName"`
		Repository string `json:"Repository"`
		Tag        string `json:"Tag"`
		ID         string `json:"ID"`
		Size       int64  `json:"Size"`
	}
	var rows []row
	for _, c := range cs {
		ref := c.Configuration.Image.Reference
		repo, tag := ui.SplitRef(ref)
		rw := row{Container: c.ID, Repository: ui.DisplayImage(repo), Tag: tag}
		if img, ok := byName[ref]; ok {
			rw.ID = strings.TrimPrefix(img.ID, "sha256:")
			if len(rw.ID) > 12 {
				rw.ID = rw.ID[:12]
			}
			for _, v := range img.Variants {
				rw.Size += v.Size
			}
		}
		rows = append(rows, rw)
	}
	switch {
	case quiet:
		seen := map[string]bool{}
		for _, rw := range rows {
			if rw.ID != "" && !seen[rw.ID] {
				seen[rw.ID] = true
				fmt.Fprintln(r.Console.Out, rw.ID)
			}
		}
	case format == "json":
		if rows == nil {
			rows = []row{}
		}
		enc := json.NewEncoder(r.Console.Out)
		enc.SetIndent("", "  ")
		return enc.Encode(rows)
	default:
		var table [][]string
		for _, rw := range rows {
			table = append(table, []string{rw.Container, rw.Repository, rw.Tag, rw.ID, humanBytes(rw.Size)})
		}
		ui.Table(r.Console.Out, []string{"CONTAINER", "REPOSITORY", "TAG", "IMAGE ID", "SIZE"}, table)
	}
	return nil
}

func humanBytes(b int64) string {
	const unit = 1024
	if b < unit {
		return strconv.FormatInt(b, 10) + "B"
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f%cB", float64(b)/float64(div), "KMGTPE"[exp])
}

// CopyOptions configure Copy.
type CopyOptions struct {
	// Index picks one replica.
	Index int
	// All includes containers created by `run`.
	All bool
	// FollowLink copies what a symbolic link at the source points to.
	FollowLink bool
}

// Copy transfers files between the host and a service's containers. Files
// copied to a service reach every replica unless Index picks one, as Docker
// does; they are read from the first.
func (r *Runner) Copy(ctx context.Context, src, dst string, o CopyOptions) error {
	split := func(p string) (service, rest string, ok bool) {
		service, rest, ok = strings.Cut(p, ":")
		if !ok || strings.HasPrefix(p, "/") || strings.HasPrefix(p, ".") {
			return "", p, false
		}
		return service, rest, true
	}
	targets := func(service string) ([]string, error) {
		if o.Index > 0 {
			c, err := r.findContainer(ctx, service, o.Index, true)
			if err != nil {
				return nil, err
			}
			return []string{c.ID}, nil
		}
		cs, err := r.containers(ctx, true)
		if err != nil {
			return nil, err
		}
		cs = serviceContainers(cs, []string{service}, o.All)
		if len(cs) == 0 {
			return nil, fmt.Errorf("service %q has no container", service)
		}
		return ids(cs), nil
	}
	from, srcPath, fromService := split(src)
	to, dstPath, toService := split(dst)
	switch {
	case fromService && toService:
		return fmt.Errorf("copying between services is not supported")
	case fromService:
		if o.FollowLink {
			r.Console.Warn("--follow-link is ignored: the container runtime cannot follow a link inside a container")
		}
		cs, err := targets(from)
		if err != nil {
			return err
		}
		return r.Engine.Copy(ctx, cs[0]+":"+srcPath, dst)
	case toService:
		if o.FollowLink && src != "-" {
			real, err := filepath.EvalSymlinks(src)
			if err != nil {
				return err
			}
			src = real
		}
		cs, err := targets(to)
		if err != nil {
			return err
		}
		for _, id := range cs {
			if err := r.Engine.Copy(ctx, src, id+":"+dstPath); err != nil {
				return err
			}
		}
		return nil
	}
	return fmt.Errorf("one of the paths must name a service, as in SERVICE:PATH")
}

// ProjectSummary describes one compose project known to the runtime.
type ProjectSummary struct {
	Name        string `json:"Name"`
	Status      string `json:"Status"`
	ConfigFiles string `json:"ConfigFiles"`
}

// ListProjects discovers projects from container labels.
// keep, when set, picks projects by name.
func ListProjects(ctx context.Context, e *engine.Engine, all bool, keep func(string) bool) ([]ProjectSummary, error) {
	cs, err := e.ListContainers(ctx, true, project.LabelProject)
	if err != nil {
		return nil, err
	}
	type counts struct {
		running, exited int
		files           string
	}
	byProject := map[string]*counts{}
	for _, c := range cs {
		name := c.Label(project.LabelProject)
		if name == "" || name == DockerProject || keep != nil && !keep(name) {
			continue
		}
		cnt := byProject[name]
		if cnt == nil {
			cnt = &counts{}
			byProject[name] = cnt
		}
		if c.Running() {
			cnt.running++
		} else {
			cnt.exited++
		}
		if f := c.Label(project.LabelConfigFiles); f != "" {
			cnt.files = f
		}
	}
	var out []ProjectSummary
	for _, name := range slices.Sorted(maps.Keys(byProject)) {
		cnt := byProject[name]
		if !all && cnt.running == 0 {
			continue
		}
		var parts []string
		if cnt.running > 0 {
			parts = append(parts, fmt.Sprintf("running(%d)", cnt.running))
		}
		if cnt.exited > 0 {
			parts = append(parts, fmt.Sprintf("exited(%d)", cnt.exited))
		}
		out = append(out, ProjectSummary{Name: name, Status: strings.Join(parts, ", "), ConfigFiles: cnt.files})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}
