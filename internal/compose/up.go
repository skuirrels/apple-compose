package compose

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/compose-spec/compose-go/v2/graph"
	"github.com/compose-spec/compose-go/v2/types"

	"github.com/skuirrels/apple-compose/internal/engine"
	"github.com/skuirrels/apple-compose/internal/project"
	"github.com/skuirrels/apple-compose/internal/state"
	"github.com/skuirrels/apple-compose/internal/ui"
)

// UpOptions configure Up.
type UpOptions struct {
	Detach        bool
	Build         bool
	NoBuild       bool
	ForceRecreate bool
	NoRecreate    bool
	// RenewAnonVolumes gives a recreated container new anonymous volumes
	// instead of its predecessor's.
	RenewAnonVolumes   bool
	AlwaysRecreateDeps bool
	NoStart            bool
	RemoveOrphans      bool
	Pull               PullPolicy
	QuietPull          bool
	Wait               bool
	WaitTimeout        time.Duration
	// Timeout replaces the services' grace periods when set; zero kills.
	Timeout     *time.Duration
	AbortOnExit bool
	// AbortOnFailure stops everything once a container exits with an error.
	AbortOnFailure     bool
	QuietBuild         bool
	Timestamps         bool
	IgnoreOrphans      bool
	ExitCodeFrom       string
	Attach             []string
	NoAttach           []string
	AttachDependencies bool
	NoLogPrefix        bool
	NoDeps             bool
	Scale              map[string]int
	// Parallelism bounds how many services start at once. VM boots are
	// heavy, so the default is modest.
	Parallelism int
	// Services names the services given on the command line; without
	// AttachDependencies only these are attached to, as Docker does.
	Services []string
	// startTimeout bounds how long a container may take to report running.
	StartTimeout time.Duration
}

// startRecord tracks a container started during this Up.
type startRecord struct {
	container *engine.Container
	service   types.ServiceConfig
	started   time.Time
	// exit reports the end of the container when running in the foreground.
	exit chan containerExit
}

// containerExit is the end of an attached container.
type containerExit struct {
	code int
	at   time.Time
}

// Up creates and starts the project. It returns the process exit code the
// command should finish with.
func (r *Runner) Up(ctx context.Context, o UpOptions) (int, error) {
	if o.Parallelism <= 0 {
		o.Parallelism = 4
	}
	if o.StartTimeout <= 0 {
		o.StartTimeout = 2 * time.Minute
	}
	if o.ExitCodeFrom != "" {
		o.AbortOnExit = true
		if _, err := r.Project.GetService(o.ExitCodeFrom); err != nil {
			return 1, fmt.Errorf("--exit-code-from: %w", err)
		}
	}
	if o.Wait && !o.AbortOnExit && !o.AbortOnFailure {
		// --wait returns once the services are up, which an attached
		// session never does by itself.
		o.Detach = true
	}
	if err := r.Engine.CheckRunning(ctx); err != nil {
		return 1, err
	}
	if err := r.Project.CheckContainerNameUnicity(); err != nil {
		return 1, err
	}
	if err := r.EnsureNetworks(ctx); err != nil {
		return 1, err
	}
	// Images come before volumes: a fresh volume is filled from the first
	// image that mounts it.
	imgOpts := ImageOptions{Build: o.Build, NoBuild: o.NoBuild, Pull: o.Pull, Quiet: o.QuietPull, QuietBuild: o.QuietBuild}
	for _, name := range serviceOrder(r.Project, r.Project.ServiceNames()) {
		s, _ := r.Project.GetService(name)
		if err := r.EnsureImage(ctx, s, imgOpts); err != nil {
			return 1, err
		}
	}
	if err := r.EnsureVolumes(ctx); err != nil {
		return 1, err
	}
	r.warnSharedVolumes()

	existing, err := r.containers(ctx, true)
	if err != nil {
		return 1, err
	}
	// replaced holds the containers that had to go with a network whose
	// definition changed, and the anonymous volumes their successors keep.
	replaced, err := r.replaceNetworks(ctx, existing, o)
	if err != nil {
		return 1, err
	}
	existing = slices.DeleteFunc(existing, func(c engine.Container) bool {
		_, gone := replaced[c.ID]
		return gone
	})
	byName := map[string]engine.Container{}
	for _, c := range existing {
		byName[c.ID] = c
	}

	attached := !o.Detach || o.AbortOnExit || o.AbortOnFailure
	var (
		mu      sync.Mutex
		records []*startRecord
		logs    *logSink
	)
	if attached {
		logs = r.newLogSink(o)
	}

	recreated := map[string]bool{}
	// The graph walk cancels its context when it returns, so long-lived
	// attach processes must hang off the caller's context instead.
	bg := ctx
	visit := func(ctx context.Context, name string, s types.ServiceConfig) error {
		if err := r.waitDependencies(ctx, s, o.Scale); err != nil {
			return err
		}
		if s.Provider != nil {
			if o.NoStart {
				return nil
			}
			return r.runProvider(ctx, s, "up")
		}
		s = r.withInjected(s)
		hash, err := ServiceHash(s)
		if err != nil {
			return err
		}
		replicas := s.GetScale()
		if n, ok := o.Scale[name]; ok {
			replicas = n
		}
		if s.ContainerName != "" && replicas > 1 {
			return fmt.Errorf("service %s: container_name cannot be used with more than one replica", name)
		}
		// Retire surplus replicas.
		for _, c := range existing {
			if c.Label(project.LabelService) != name || c.Label(project.LabelOneOff) == "True" {
				continue
			}
			if containerNumber(c) > replicas {
				if err := r.stopContainers(ctx, []engine.Container{c}, o.Timeout); err != nil {
					return err
				}
				if err := r.removeContainers(ctx, []engine.Container{c}, true); err != nil {
					return err
				}
			}
		}
		depRecreated, depRestart := false, false
		mu.Lock()
		for name, d := range s.DependsOn {
			depRecreated = depRecreated || recreated[name] && o.AlwaysRecreateDeps
			depRestart = depRestart || recreated[name] && d.Restart
		}
		mu.Unlock()
		image := ""
		if !o.NoRecreate {
			if image, err = r.imageDigest(ctx, s); err != nil {
				return err
			}
		}
		for n := 1; n <= replicas; n++ {
			cname := project.ContainerName(r.Project, s, n)
			cur, exists := byName[cname]
			action := "create"
			if exists {
				switch {
				case o.NoRecreate:
					action = "keep"
				case o.ForceRecreate || depRecreated || cur.Label(project.LabelConfigHash) != hash || imageChanged(cur, image),
					// Containers made before deploy.restart_policy was
					// honoured lack the policy.
					cur.Label(LabelRestart) != restartLabel(restartPolicy(s)):
					action = "recreate"
				case depRestart && cur.Running():
					action = "restart"
				default:
					action = "keep"
				}
			}
			kept, wasReplaced := replaced[cname]
			rec, err := r.applyContainer(ctx, bg, s, n, cname, hash, action, &cur, kept, o, logs)
			if err != nil {
				return err
			}
			if action == "recreate" || wasReplaced {
				mu.Lock()
				recreated[name] = true
				mu.Unlock()
			}
			if rec != nil {
				mu.Lock()
				records = append(records, rec)
				mu.Unlock()
			}
		}
		return nil
	}
	if err := graph.InDependencyOrder(ctx, r.Project, visit, graph.WithMaxConcurrency(o.Parallelism)); err != nil {
		return 1, err
	}

	if !o.IgnoreOrphans {
		if err := r.handleOrphans(ctx, existing, o.RemoveOrphans, o.Timeout); err != nil {
			return 1, err
		}
	}

	if o.Wait {
		if err := r.waitAllHealthy(ctx, nil, o.WaitTimeout); err != nil {
			return 1, err
		}
	}
	if o.NoStart {
		return 0, nil
	}
	if !attached {
		return 0, r.EnsureSupervisor(ctx)
	}
	return r.attachPhase(ctx, o, records)
}

// imageDigest returns the digest a service's image reference resolves to
// locally, or "" when the image is absent, as after a dry-run build.
func (r *Runner) imageDigest(ctx context.Context, s types.ServiceConfig) (string, error) {
	img, err := r.Engine.InspectImage(ctx, project.ImageName(r.Project, s))
	if errors.Is(err, engine.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return img.Configuration.Descriptor.Digest, nil
}

// imageChanged reports whether a container was created from a different image
// than its reference now names, because the tag was rebuilt or pulled since.
// An unknown digest on either side is not a change.
func imageChanged(c engine.Container, digest string) bool {
	was := c.Configuration.Image.Descriptor.Digest
	return was != "" && digest != "" && was != digest
}

// applyContainer brings one replica to the desired state. kept are the
// anonymous volumes a container created afresh takes over, by mount target.
func (r *Runner) applyContainer(ctx, bg context.Context, s types.ServiceConfig, number int, name, hash, action string, cur *engine.Container, kept map[string]string, o UpOptions, logs *logSink) (*startRecord, error) {
	attached := logs != nil
	switch action {
	case "keep":
		if cur.Running() {
			r.Console.Step("Container", name, "Running")
			if err := r.RefreshHosts(ctx); err != nil {
				return nil, err
			}
			if attached {
				return r.followExisting(bg, s, cur, logs, o), nil
			}
			return nil, nil
		}
		if o.NoStart {
			r.Console.Step("Container", name, "Created")
			return nil, nil
		}
		return r.startContainer(ctx, bg, s, name, o, logs, "Started")
	case "restart":
		// depends_on.restart: a dependency was replaced under this one.
		if err := r.stopContainers(ctx, []engine.Container{*cur}, o.Timeout); err != nil {
			return nil, err
		}
		if o.NoStart {
			return nil, nil
		}
		return r.startContainer(ctx, bg, s, name, o, logs, "Restarted")
	case "recreate":
		if !o.RenewAnonVolumes {
			var err error
			if kept, err = r.anonymousVolumes(ctx, s, cur); err != nil {
				return nil, err
			}
		}
		// A service that cannot be translated must fail while the old
		// container, and its hold on its anonymous volumes, still exists.
		anon, fresh := planAnonymousVolumes(s, kept)
		args, err := r.containerArgs(s, number, name, hash, anon)
		if err != nil {
			return nil, err
		}
		if err := r.createAnonymousVolumes(ctx, s, fresh); err != nil {
			return nil, err
		}
		if cur.Running() {
			if err := r.stopContainers(ctx, []engine.Container{*cur}, o.Timeout); err != nil {
				return nil, r.discardVolumes(ctx, fresh, err)
			}
		}
		if err := r.Engine.Delete(ctx, []string{name}, true); err != nil {
			return nil, r.discardVolumes(ctx, fresh, err)
		}
		if err := r.createContainer(ctx, name, args, fresh); err != nil {
			return nil, err
		}
		if o.NoStart {
			r.Console.Step("Container", name, "Recreated")
			return nil, nil
		}
		return r.startContainer(ctx, bg, s, name, o, logs, "Recreated")
	default:
		anon, fresh := planAnonymousVolumes(s, kept)
		args, err := r.containerArgs(s, number, name, hash, anon)
		if err != nil {
			return nil, err
		}
		if err := r.createAnonymousVolumes(ctx, s, fresh); err != nil {
			return nil, err
		}
		if err := r.createContainer(ctx, name, args, fresh); err != nil {
			return nil, err
		}
		if o.NoStart {
			r.Console.Step("Container", name, "Created")
			return nil, nil
		}
		return r.startContainer(ctx, bg, s, name, o, logs, "Started")
	}
}

// anonymousVolumes returns the anonymous volumes of the container being
// replaced, by mount target, so its successor keeps their data as Docker's
// does. Only targets the service still declares without a source count, and
// only volumes that still exist and that the runtime named itself: a named
// volume the service has stopped using is not carried over.
func (r *Runner) anonymousVolumes(ctx context.Context, s types.ServiceConfig, cur *engine.Container) (map[string]string, error) {
	mounted := cur.VolumeMounts()
	out := map[string]string{}
	for _, v := range s.Volumes {
		if v.Type != "volume" || v.Source != "" {
			continue
		}
		target := path.Clean(v.Target)
		name := mounted[target]
		if name == "" {
			continue
		}
		vol, err := r.Engine.InspectVolume(ctx, name)
		if errors.Is(err, engine.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if vol.Anonymous() {
			out[target] = name
		}
	}
	return out, nil
}

// containerArgs translates one replica into `container create` arguments. anon
// holds its anonymous volumes by mount target.
func (r *Runner) containerArgs(s types.ServiceConfig, number int, name, hash string, anon map[string]string) ([]string, error) {
	hostsPath, err := r.hostsPathFor(name)
	if err != nil {
		return nil, err
	}
	return r.createArgs(createSpec{service: s, name: name, number: number, hash: hash, hostsPath: hostsPath, anonVolumes: anon})
}

// createContainer creates one replica from its translated arguments. fresh
// are the volumes made for it, which go again when it cannot be created.
func (r *Runner) createContainer(ctx context.Context, name string, args []string, fresh []newVolume) error {
	if _, err := r.Engine.Create(ctx, args...); err != nil {
		r.Console.Fail("Container", name, "Creating", err)
		return r.discardVolumes(ctx, fresh, err)
	}
	if !r.Engine.DryRun {
		clearStopped(r.Project.Name, []string{name})
		clearRestarts(r.Project.Name, []string{name})
	}
	// Peers that are already running must be resolvable from the very
	// first instruction of the new container, so its hosts file is filled
	// in before it starts; its own address is added once it is running.
	if err := r.RefreshHosts(ctx, name); err != nil {
		return err
	}
	return nil
}

// startHint decorates runtime start failures whose cause is well known.
func startHint(err error) error {
	if err != nil && strings.Contains(err.Error(), "storage device attachment is invalid") {
		return fmt.Errorf("%w (a named volume is already attached to another running container; the runtime attaches each volume to one container at a time)", err)
	}
	return err
}

// startContainer starts a created container, detached or attached, and waits
// for it to report an address so peers can be told about it.
func (r *Runner) startContainer(ctx, bg context.Context, s types.ServiceConfig, name string, o UpOptions, logs *logSink, verb string) (*startRecord, error) {
	rec := &startRecord{service: s, started: time.Now()}
	if r.Engine.DryRun {
		_, _ = r.Engine.Mutate(ctx, "start", name)
		r.Console.Step("Container", name, verb)
		return nil, nil
	}
	clearStopped(r.Project.Name, []string{name})
	switch {
	case logs != nil:
		rec.exit = make(chan containerExit, 1)
		w := logs.Writer(s.Name)
		// The foreground session restarts this container itself; the
		// project's supervisor, if any, must leave it alone meanwhile.
		markForeground(r.Project.Name, []string{name})
		go r.attachLoop(bg, s, name, w, rec.exit, o)
	case r.exitCodeNeeded(s.Name):
		// A dependent waits for this container to complete successfully,
		// and the runtime only reports exit codes to an attached client.
		done := r.trackExit(name)
		go func() {
			code, err := r.Engine.AttachBackground(bg, name, holdsStdin(s), discard, discard)
			if err != nil {
				code = 1
			}
			r.recordExit(name, code)
			done <- code
		}()
	default:
		r.warnDetachedStdin(s)
		if err := startHint(r.Engine.Start(ctx, name)); err != nil {
			r.Console.Fail("Container", name, "Starting", err)
			return nil, err
		}
	}
	c, err := r.waitRunning(ctx, name, o.StartTimeout)
	if err != nil {
		r.Console.Fail("Container", name, "Starting", err)
		return nil, err
	}
	rec.container = c
	if len(s.PostStart) > 0 && c.Running() {
		if err := r.runHooks(ctx, name, "post_start", s.PostStart); err != nil {
			r.Console.Fail("Container", name, "Starting", err)
			return nil, err
		}
	}
	r.Console.Step("Container", name, verb)
	if err := r.RefreshHosts(ctx); err != nil {
		return nil, err
	}
	return rec, nil
}

// attachLoop runs `container start --attach` for a container, re-running it
// when the service's restart policy asks for it, and reports the final exit
// code on done.
func (r *Runner) attachLoop(ctx context.Context, s types.ServiceConfig, name string, w io.Writer, done chan<- containerExit, o UpOptions) {
	tracked := r.trackExit(name)
	defer clearForeground(r.Project.Name, []string{name})
	policy := restartPolicy(s)
	for restarts := 0; ; restarts++ {
		if restarts > 0 {
			// Peers must learn the new address once the container is up
			// again; the first start is handled by startContainer.
			go r.refreshWhenRunning(ctx, name, time.Now())
		}
		code, err := r.Engine.AttachBackground(ctx, name, holdsStdin(s), w, w)
		if err != nil {
			fmt.Fprintf(r.Console.Err, "%s: %v\n", name, err)
			code = 1
		}
		// A final line without a newline would otherwise stay buffered.
		if p, ok := w.(interface{ Flush() }); ok {
			p.Flush()
		}
		ended := containerExit{code: code, at: time.Now()}
		r.recordExit(name, code)
		select {
		case tracked <- code:
		default:
		}
		if ctx.Err() != nil || !shouldRestart(policy, code) || retriesExhausted(policy, restarts) || o.AbortOnExit || o.AbortOnFailure {
			if ctx.Err() == nil {
				r.Console.Info("%s exited with code %d", name, code)
			}
			done <- ended
			return
		}
		r.Console.Info("%s exited with code %d, restarting (%s)", name, code, policy)
		select {
		case <-ctx.Done():
			done <- ended
			return
		case <-time.After(time.Second):
		}
		r.waitStopped(ctx, name)
	}
}

// stopLag bounds waitStopped.
var stopLag = 10 * time.Second

// waitStopped waits until the runtime records that a container has stopped.
// It hands over the exit code a little earlier, and on a busy machine refuses
// to start the container again for as long as it still counts as running.
func (r *Runner) waitStopped(ctx context.Context, name string) {
	for deadline := time.Now().Add(stopLag); time.Now().Before(deadline); {
		c, err := r.Engine.InspectContainer(ctx, name)
		if err != nil || !c.Running() {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// refreshWhenRunning waits for a container (re)started after `since` to
// report an address, then rewrites the project's hosts files.
func (r *Runner) refreshWhenRunning(ctx context.Context, name string, since time.Time) {
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		c, err := r.Engine.InspectContainer(ctx, name)
		if err != nil {
			return
		}
		if c.Running() && c.PrimaryIP() != "" && !c.Status.StartedDate.Before(since.Add(-time.Second)) {
			_ = r.RefreshHosts(ctx)
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// followExisting streams logs from a container that was already running.
func (r *Runner) followExisting(ctx context.Context, s types.ServiceConfig, c *engine.Container, logs *logSink, o UpOptions) *startRecord {
	rec := &startRecord{service: s, container: c, started: c.Status.StartedDate, exit: make(chan containerExit, 1)}
	w := logs.Writer(s.Name)
	go func() {
		code := r.followLogs(ctx, c.ID, w)
		ended := containerExit{code: code, at: time.Now()}
		if ctx.Err() == nil {
			r.Console.Info("%s exited", c.ID)
		}
		rec.exit <- ended
	}()
	return rec
}

// followLogs runs `container logs --follow` until the container stops, then
// returns an unknown exit code of 0.
func (r *Runner) followLogs(ctx context.Context, id string, w io.Writer) int {
	r.followFrom(ctx, id, w, -1)
	return 0
}

// followFrom streams a container's output until it stops, starting with the
// last tail lines already stored, or all of them when tail is negative.
func (r *Runner) followFrom(ctx context.Context, id string, w io.Writer, tail int) {
	lctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := r.Engine.LogsCommand(lctx, id, true, tail)
	cmd.Stdout = w
	cmd.Stderr = w
	engine.Detach(cmd)
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(r.Console.Err, "%s: cannot follow logs: %v\n", id, err)
		return
	}
	go func() {
		for {
			select {
			case <-lctx.Done():
				return
			case <-time.After(time.Second):
			}
			c, err := r.Engine.InspectContainer(lctx, id)
			if err != nil || !c.Running() {
				cancel()
				return
			}
		}
	}()
	_ = cmd.Wait()
	if p, ok := w.(interface{ Flush() }); ok {
		p.Flush()
	}
}

// shouldRestart applies compose restart semantics to an exit code.
func shouldRestart(policy string, code int) bool {
	switch {
	case policy == "always" || policy == "unless-stopped":
		return true
	case policy == "on-failure" || len(policy) > len("on-failure") && policy[:len("on-failure")] == "on-failure":
		return code != 0
	}
	return false
}

// recordExit stores an exit code so `wait` and completed_successfully checks
// can see it later; the runtime itself does not retain exit codes.
func (r *Runner) recordExit(name string, code int) {
	dir, err := state.ProjectDir(r.Project.Name)
	if err != nil {
		return
	}
	exits := filepath.Join(dir, "exit")
	_ = os.MkdirAll(exits, 0o755)
	_ = os.WriteFile(filepath.Join(exits, name), []byte(strconv.Itoa(code)), 0o644)
}

// recordedExit returns a stored exit code, if any.
func (r *Runner) recordedExit(name string) (int, bool) {
	dir, err := state.ProjectDir(r.Project.Name)
	if err != nil {
		return 0, false
	}
	b, err := os.ReadFile(filepath.Join(dir, "exit", name))
	if err != nil {
		return 0, false
	}
	code, err := strconv.Atoi(string(b))
	return code, err == nil
}

// waitDependencies enforces depends_on conditions before a service starts.
func (r *Runner) waitDependencies(ctx context.Context, s types.ServiceConfig, scale map[string]int) error {
	if r.Engine.DryRun {
		return nil
	}
	for _, dep := range slices.Sorted(maps.Keys(s.DependsOn)) {
		d := s.DependsOn[dep]
		ds, err := r.Project.GetService(dep)
		if err != nil {
			if !d.Required {
				continue
			}
			return fmt.Errorf("service %s depends on undefined service %s", s.Name, dep)
		}
		if ds.Provider != nil {
			// It has no container; its provider has already reported.
			continue
		}
		cs, err := r.containers(ctx, true)
		if err != nil {
			return err
		}
		cs = serviceContainers(cs, []string{dep}, false)
		// Only the replicas this project expects count; stale extras
		// left by an interrupted run are cleaned up when their service
		// is visited.
		replicas := ds.GetScale()
		if n, ok := scale[dep]; ok {
			replicas = n
		}
		var expected []engine.Container
		for _, c := range cs {
			if n := containerNumber(c); n >= 1 && n <= replicas {
				expected = append(expected, c)
			}
		}
		cs = expected
		if len(cs) == 0 {
			if d.Required {
				return fmt.Errorf("dependency %s of %s has no containers", dep, s.Name)
			}
			continue
		}
		for i := range cs {
			c := &cs[i]
			switch d.Condition {
			case "", types.ServiceConditionStarted:
			case types.ServiceConditionHealthy:
				spec, err := r.healthcheck(ctx, ds)
				if err != nil {
					return err
				}
				if spec == nil {
					return fmt.Errorf("service %s depends on %s being healthy, but %s has no healthcheck", s.Name, dep, dep)
				}
				if !c.Running() {
					return fmt.Errorf("dependency %s of %s is not running", c.ID, s.Name)
				}
				r.Console.Info(" %s Waiting for %s to be healthy", r.Console.Paint("36", "⠿"), c.ID)
				if err := r.waitHealthy(ctx, c, spec, c.Status.StartedDate); err != nil {
					return fmt.Errorf("dependency failed to start: %w", err)
				}
				r.stepOnce("healthy:"+c.ID, "Container", c.ID, "Healthy")
			case types.ServiceConditionCompletedSuccessfully:
				if err := r.waitCompleted(ctx, c); err != nil {
					return err
				}
				r.Console.Step("Container", c.ID, "Exited (0)")
			default:
				return fmt.Errorf("service %s: unknown depends_on condition %q", s.Name, d.Condition)
			}
		}
	}
	return nil
}

// exitCodeNeeded reports whether another service waits for this one to
// complete successfully.
func (r *Runner) exitCodeNeeded(service string) bool {
	for _, s := range r.Project.Services {
		if d, ok := s.DependsOn[service]; ok && d.Condition == types.ServiceConditionCompletedSuccessfully {
			return true
		}
	}
	return false
}

// waitCompleted blocks until the container has stopped with exit code zero.
func (r *Runner) waitCompleted(ctx context.Context, c *engine.Container) error {
	r.Console.Info(" %s Waiting for %s to complete", r.Console.Paint("36", "⠿"), c.ID)
	if ch, ok := r.trackedExit(c.ID); ok {
		select {
		case code := <-ch:
			ch <- code
			if code != 0 {
				return fmt.Errorf("dependency failed to start: container %s exited (%d)", c.ID, code)
			}
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	for {
		cur, err := r.Engine.InspectContainer(ctx, c.ID)
		if err != nil {
			return err
		}
		if !cur.Running() {
			code, ok := r.recordedExit(c.ID)
			if !ok {
				r.warnOnce("exit:"+c.ID, "exit status of %s is unknown because it was not started by this process; assuming success", c.ID)
				return nil
			}
			if code != 0 {
				return fmt.Errorf("dependency failed to start: container %s exited (%d)", c.ID, code)
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// handleOrphans removes or reports containers whose service left the project.
func (r *Runner) handleOrphans(ctx context.Context, existing []engine.Container, remove bool, timeout *time.Duration) error {
	known := map[string]bool{}
	for _, n := range r.Project.ServiceNames() {
		known[n] = true
	}
	for _, n := range r.Project.DisabledServiceNames() {
		known[n] = true
	}
	var orphans []engine.Container
	for _, c := range existing {
		if c.Label(project.LabelOneOff) == "True" {
			continue
		}
		if !known[c.Label(project.LabelService)] {
			orphans = append(orphans, c)
		}
	}
	if len(orphans) == 0 {
		return nil
	}
	if !remove {
		names := ids(orphans)
		r.Console.Warn("found orphan containers (%v) for this project; remove them with --remove-orphans", names)
		return nil
	}
	if err := r.stopContainers(ctx, orphans, timeout); err != nil {
		return err
	}
	return r.removeContainers(ctx, orphans, true)
}

// waitAllHealthy implements --wait, for the named services or all of them.
func (r *Runner) waitAllHealthy(ctx context.Context, services []string, timeout time.Duration) error {
	if r.Engine.DryRun {
		return nil
	}
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	wctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cs, err := r.containers(wctx, true)
	if err != nil {
		return err
	}
	for i := range cs {
		c := &cs[i]
		if c.Label(project.LabelOneOff) == "True" {
			continue
		}
		s, err := r.Project.GetService(c.Label(project.LabelService))
		if err != nil || len(services) > 0 && !slices.Contains(services, s.Name) {
			continue
		}
		if !c.Running() {
			return fmt.Errorf("container %s is not running", c.ID)
		}
		spec, err := r.healthcheck(wctx, s)
		if err != nil {
			return err
		}
		if spec != nil {
			if err := r.waitHealthy(wctx, c, spec, c.Status.StartedDate); err != nil {
				return err
			}
			r.stepOnce("healthy:"+c.ID, "Container", c.ID, "Healthy")
		}
	}
	return nil
}

// logSink hands out the writers container output goes to in the foreground.
type logSink struct {
	set   *ui.PrefixSet
	show  map[string]bool
	stamp bool
}

func (r *Runner) newLogSink(o UpOptions) *logSink {
	names := r.attachNames(o)
	l := &logSink{set: ui.NewPrefixSet(r.Console, r.Console.Out, names, o.NoLogPrefix), show: map[string]bool{}, stamp: o.Timestamps}
	for _, n := range names {
		l.show[n] = true
	}
	return l
}

// Writer returns where a service's output goes: nowhere, for one that is not
// attached to. Its container is still watched, since its exit counts.
func (l *logSink) Writer(service string) io.Writer {
	if !l.show[service] {
		return discard
	}
	w := l.set.Writer(service)
	if l.stamp {
		w = Timestamped(w)
	}
	return w
}

// holdsStdin reports whether a service's stdin has to be held open while it
// runs. With a terminal the runtime keeps it open by itself.
func holdsStdin(s types.ServiceConfig) bool { return s.StdinOpen && !s.Tty }

// warnDetachedStdin says that stdin_open cannot be honoured in the background.
func (r *Runner) warnDetachedStdin(s types.ServiceConfig) {
	if holdsStdin(s) {
		r.warnOnce("stdin:"+s.Name, "service %s: the container runtime closes the stdin of a container started in the background, so `stdin_open` has no effect there; add `tty: true` to keep it open", s.Name)
	}
}

// attachNames returns the services whose output is shown in the foreground.
// As in Docker, --attach overrides a service's own `attach: false`.
func (r *Runner) attachNames(o UpOptions) []string {
	var names []string
	skip := map[string]bool{}
	for _, n := range o.NoAttach {
		skip[n] = true
	}
	only := map[string]bool{}
	for _, n := range o.Attach {
		only[n] = true
	}
	if len(only) == 0 && !o.AttachDependencies {
		for _, n := range o.Services {
			only[n] = true
		}
	}
	for _, n := range serviceOrder(r.Project, r.Project.ServiceNames()) {
		if skip[n] {
			continue
		}
		if len(only) > 0 && !only[n] {
			continue
		}
		if s, err := r.Project.GetService(n); len(o.Attach) == 0 && err == nil && s.Attach != nil && !*s.Attach {
			continue
		}
		names = append(names, n)
	}
	return names
}

// attachPhase keeps the foreground session alive until the containers exit or
// the user interrupts, then stops the project.
func (r *Runner) attachPhase(ctx context.Context, o UpOptions, records []*startRecord) (int, error) {
	if len(records) == 0 {
		return 0, nil
	}
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigs)

	type exited struct {
		rec *startRecord
		containerExit
	}
	exits := make(chan exited, len(records))
	for _, rec := range records {
		go func(rec *startRecord) {
			exits <- exited{rec, <-rec.exit}
		}(rec)
	}
	remaining := len(records)
	exitCode := 0
	codes := map[string]int{}
	// first is the earliest exit. Containers that end close together may be
	// reported in either order, so their exit times decide.
	var first *containerExit
	record := func(e exited) {
		remaining--
		codes[e.rec.service.Name] = e.code
		if o.AbortOnFailure && !o.AbortOnExit && e.code == 0 {
			return
		}
		if first == nil || e.at.Before(first.at) {
			first = &e.containerExit
		}
	}
	abort, exitAborted := false, false
	for remaining > 0 && !abort {
		select {
		case e := <-exits:
			record(e)
			if o.AbortOnExit || o.AbortOnFailure && e.code != 0 {
				abort, exitAborted = true, true
			}
		case <-sigs:
			r.Console.Info("Gracefully stopping... (press Ctrl+C again to force)")
			abort = true
			go func() {
				<-sigs
				cs, _ := r.containers(context.Background(), false)
				_ = r.Engine.Kill(context.Background(), ids(cs), "")
			}()
		case <-ctx.Done():
			abort = true
		}
	}
	if abort {
		stopCtx := context.Background()
		cs, err := r.containers(stopCtx, false)
		if err == nil {
			_ = r.stopContainers(stopCtx, orderContainers(r.Project, cs, true), o.Timeout)
		}
		// Drain attached processes now that their containers are gone.
		deadline := time.After(30 * time.Second)
		for remaining > 0 {
			select {
			case e := <-exits:
				record(e)
			case <-deadline:
				remaining = 0
			}
		}
	}
	switch {
	case o.ExitCodeFrom != "":
		if code, ok := codes[o.ExitCodeFrom]; ok {
			exitCode = code
		}
	case exitAborted:
		// The container that ended the session decides its exit code.
		exitCode = first.code
	}
	return exitCode, nil
}

var errInterrupted = errors.New("interrupted")

// NoStartDeps reports whether dependencies should be left out.
func (o UpOptions) NoStartDeps() bool { return o.NoDeps }
