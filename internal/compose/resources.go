package compose

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/skuirrels/apple-compose/internal/engine"
	"github.com/skuirrels/apple-compose/internal/project"
	"github.com/skuirrels/apple-compose/internal/state"
)

// EnsureNetworks creates the project's networks that do not exist yet and
// checks that external ones do.
func (r *Runner) EnsureNetworks(ctx context.Context) error {
	p := r.Project
	for _, key := range slices.Sorted(maps.Keys(p.Networks)) {
		n := p.Networks[key]
		name, err := project.NetworkName(p, key)
		if err != nil {
			return err
		}
		existing, err := r.Engine.InspectNetwork(ctx, name)
		if err != nil && !errors.Is(err, engine.ErrNotFound) {
			return err
		}
		if existing != nil {
			continue
		}
		if bool(n.External) {
			return fmt.Errorf("network %s declared as external, but could not be found", name)
		}
		if err := r.createNetwork(ctx, key, name); err != nil {
			return err
		}
	}
	return nil
}

// networkOptions translates a project network into what the runtime creates.
func networkOptions(n types.NetworkConfig) engine.NetworkOptions {
	opts := engine.NetworkOptions{Internal: n.Internal, Labels: map[string]string{}}
	maps.Copy(opts.Labels, n.Labels)
	for _, pool := range n.Ipam.Config {
		if pool == nil || pool.Subnet == "" {
			continue
		}
		if strings.Contains(pool.Subnet, ":") {
			opts.SubnetV6 = pool.Subnet
		} else {
			opts.Subnet = pool.Subnet
		}
	}
	return opts
}

// networkHash fingerprints the parts of a network's definition that reach the
// runtime, so a change to one that is ignored anyway replaces nothing.
func networkHash(n types.NetworkConfig) (string, error) {
	b, err := json.Marshal(struct {
		engine.NetworkOptions
		MTU string
	}{networkOptions(n), n.DriverOpts[optMTU]})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func (r *Runner) createNetwork(ctx context.Context, key, name string) error {
	n := r.Project.Networks[key]
	if n.Driver != "" && n.Driver != "bridge" && n.Driver != "default" {
		r.warnOnce("netdriver:"+key, "network %s: driver %q is not supported; the container runtime only offers vmnet networks", key, n.Driver)
	}
	for _, attr := range droppedNetworkAttributes(n) {
		r.warnOnce("net:"+key+attr, "network %s: `%s` is not supported by the container runtime and is ignored", key, attr)
	}
	hash, err := networkHash(n)
	if err != nil {
		return err
	}
	opts := networkOptions(n)
	opts.Labels[project.LabelProject] = r.Project.Name
	opts.Labels[project.LabelNetwork] = key
	opts.Labels[project.LabelVersion] = r.Version
	opts.Labels[project.LabelConfigHash] = hash
	if err := r.Engine.CreateNetwork(ctx, name, opts); err != nil {
		r.Console.Fail("Network", name, "Creating", err)
		return err
	}
	r.Console.Step("Network", name, "Created")
	return nil
}

// replaceNetworks recreates the project's networks whose definition changed
// since they were created. The runtime can neither change a network nor detach
// a container from one, so the containers on it go too. It returns those, with
// the anonymous volumes their successors are to keep; Up creates them again.
//
// Everything that could prevent that is checked first, so a project is not
// left without its containers.
func (r *Runner) replaceNetworks(ctx context.Context, existing []engine.Container, o UpOptions) (map[string]map[string]string, error) {
	changed := map[string]string{}
	for _, key := range slices.Sorted(maps.Keys(r.Project.Networks)) {
		n := r.Project.Networks[key]
		if bool(n.External) {
			continue
		}
		name, err := project.NetworkName(r.Project, key)
		if err != nil {
			return nil, err
		}
		cur, err := r.Engine.InspectNetwork(ctx, name)
		if errors.Is(err, engine.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		was := cur.Label(project.LabelConfigHash)
		if was == "" || cur.Label(project.LabelProject) != r.Project.Name {
			if want := networkOptions(n).Subnet; want != "" && cur.Status.IPv4Subnet != "" && want != cur.Status.IPv4Subnet {
				r.warnOnce("netsubnet:"+key, "network %s has subnet %s, not the %s it is defined with; run `down` and `up` to recreate it", name, cur.Status.IPv4Subnet, want)
			}
			continue
		}
		hash, err := networkHash(n)
		if err != nil {
			return nil, err
		}
		if was != hash {
			changed[name] = key
		}
	}
	if len(changed) == 0 {
		return nil, nil
	}
	names := slices.Sorted(maps.Keys(changed))
	if o.NoRecreate {
		r.Console.Warn("the definition of network %s changed, but --no-recreate keeps it as it is", strings.Join(names, ", "))
		return nil, nil
	}
	mine := map[string]bool{}
	for _, c := range existing {
		mine[c.ID] = true
	}
	all, err := r.Engine.ListContainers(ctx, true)
	if err != nil {
		return nil, err
	}
	var targets []engine.Container
	kept := map[string]map[string]string{}
	for i := range all {
		c := all[i]
		on := ""
		for _, n := range c.Configuration.Networks {
			if changed[n.Network] != "" {
				on = n.Network
			}
		}
		if on == "" {
			continue
		}
		s, err := r.Project.GetService(c.Label(project.LabelService))
		number := containerNumber(c)
		if !mine[c.ID] || err != nil || c.Label(project.LabelOneOff) == "True" || c.ID != project.ContainerName(r.Project, s, number) {
			return nil, fmt.Errorf("the definition of network %s changed, but container %s is attached to it and would not be created again; remove that container, or run `up` for the whole project", on, c.ID)
		}
		kept[c.ID] = map[string]string{}
		if !o.RenewAnonVolumes {
			if kept[c.ID], err = r.anonymousVolumes(ctx, s, &c); err != nil {
				return nil, err
			}
		}
		anon, _ := planAnonymousVolumes(s, kept[c.ID])
		if _, err := r.containerArgs(s, number, c.ID, "", anon); err != nil {
			return nil, err
		}
		targets = append(targets, c)
	}
	targets = orderContainers(r.Project, targets, true)
	if err := r.stopContainers(ctx, targets, o.Timeout); err != nil {
		return nil, err
	}
	if err := r.removeContainers(ctx, targets, true); err != nil {
		return nil, err
	}
	for _, name := range names {
		if err := r.Engine.DeleteNetwork(ctx, name); err != nil {
			r.Console.Fail("Network", name, "Removing", err)
			return nil, err
		}
		r.Console.Step("Network", name, "Removed")
		if err := r.createNetwork(ctx, changed[name], name); err != nil {
			return nil, err
		}
	}
	return kept, nil
}

// EnsureVolumes creates the project's named volumes that do not exist yet and
// fills them from the images of the services that mount them.
func (r *Runner) EnsureVolumes(ctx context.Context) error {
	p := r.Project
	for _, key := range slices.Sorted(maps.Keys(p.Volumes)) {
		v := p.Volumes[key]
		name, err := project.VolumeName(p, key)
		if err != nil {
			return err
		}
		if _, bind, err := r.bindBackedVolume(key); err != nil {
			return err
		} else if bind {
			continue
		}
		users := r.volumeUsers(key, name)
		if len(users) == 0 && r.mountedByDisabled(key) {
			// Only the image of a service that mounts it can fill the volume,
			// so it is created along with that service.
			continue
		}
		existing, err := r.Engine.InspectVolume(ctx, name)
		if err != nil && !errors.Is(err, engine.ErrNotFound) {
			return err
		}
		if existing != nil {
			continue
		}
		if bool(v.External) {
			return fmt.Errorf("volume %s declared as external, but could not be found", name)
		}
		if v.Driver != "" && v.Driver != "local" {
			r.warnOnce("voldriver:"+key, "volume %s: driver %q is not supported by the container runtime; a local volume is created instead", key, v.Driver)
		}
		labels := map[string]string{
			project.LabelProject: p.Name,
			project.LabelVolume:  key,
			project.LabelVersion: r.Version,
		}
		for k, val := range v.Labels {
			labels[k] = val
		}
		opts := map[string]string{}
		for k, val := range v.DriverOpts {
			switch k {
			case "size", "journal":
				opts[k] = val
			default:
				r.warnOnce("volopt:"+key+k, "volume %s: driver option %q is not supported and is ignored", key, k)
			}
		}
		if err := r.Engine.CreateVolume(ctx, name, labels, opts); err != nil {
			r.Console.Fail("Volume", name, "Creating", err)
			return err
		}
		r.Console.Step("Volume", name, "Created")
		if err := r.fillNamedVolume(ctx, name, users); err != nil {
			return err
		}
	}
	return nil
}

// PullPolicy decides how an image is obtained before a container is created.
type PullPolicy string

// Pull policies, as in the compose specification.
const (
	PullDefault PullPolicy = ""
	PullAlways  PullPolicy = "always"
	PullMissing PullPolicy = "missing"
	PullNever   PullPolicy = "never"
	PullBuild   PullPolicy = "build"
)

// ImageOptions steer EnsureImage.
type ImageOptions struct {
	Build   bool // force a build for services with a build section
	NoBuild bool // never build
	Pull    PullPolicy
	// Quiet hides the progress of a pull, or of BuildService.
	Quiet bool
	// QuietBuild hides the output of a build EnsureImage makes.
	QuietBuild bool
	NoCache    bool
	PullBuild  bool
	// SSH forwards the SSH agent to the build even where the file does not.
	SSH bool
	// Memory is the builder's memory limit, in the runtime's notation.
	Memory string
}

// EnsureImage makes the service's image available locally, building or
// pulling as its pull policy requires.
func (r *Runner) EnsureImage(ctx context.Context, s types.ServiceConfig, o ImageOptions) error {
	if s.Provider != nil {
		return nil
	}
	image := project.ImageName(r.Project, s)
	policy := o.Pull
	var every time.Duration
	if policy == PullDefault {
		p, d, err := s.GetPullPolicy()
		if err != nil {
			return fmt.Errorf("service %s: %w", s.Name, err)
		}
		policy, every = PullPolicy(p), d
	}
	if policy == types.PullPolicyIfNotPresent {
		policy = PullMissing
	}
	buildOpts := o
	buildOpts.Quiet = o.QuietBuild
	present, err := r.Engine.HasImage(ctx, image)
	if err != nil {
		return err
	}
	if s.Build != nil {
		switch {
		case o.NoBuild:
			if !present {
				return fmt.Errorf("service %s: image %s is missing and --no-build was given", s.Name, image)
			}
			return nil
		case o.Build || policy == PullBuild || !present:
			return r.BuildService(ctx, s, buildOpts)
		default:
			return nil
		}
	}
	switch policy {
	case PullAlways:
		return r.pull(ctx, s, image, o.Quiet)
	case PullNever:
		if !present {
			return fmt.Errorf("service %s: image %s is not present locally and pull_policy is never", s.Name, image)
		}
		return nil
	case types.PullPolicyRefresh:
		if present && !pullDue(image, every) {
			return nil
		}
		return r.pull(ctx, s, image, o.Quiet)
	default:
		if present {
			return nil
		}
		return r.pull(ctx, s, image, o.Quiet)
	}
}

func (r *Runner) pull(ctx context.Context, s types.ServiceConfig, image string, quiet bool) error {
	r.Console.Info(" %s Pulling %s", r.Console.Paint("36", "⠿"), image)
	var out io.Writer = r.Console.Err
	if quiet {
		out = discard
	}
	if err := r.Engine.Pull(ctx, image, s.Platform, out, out); err != nil {
		r.Console.Fail("Image", image, "Pulling", err)
		return err
	}
	if !r.Engine.DryRun {
		recordPull(image)
	}
	r.Console.Step("Image", image, "Pulled")
	return nil
}

// pullRecord is the file whose modification time says when an image was last
// pulled, which the runtime does not keep.
func pullRecord(image string) (string, error) {
	dir, err := state.PulledDir()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(image))
	return filepath.Join(dir, hex.EncodeToString(sum[:])), nil
}

func recordPull(image string) {
	if p, err := pullRecord(image); err == nil {
		_ = os.WriteFile(p, []byte(image), 0o644)
	}
}

// pullDue reports whether an image was last pulled longer ago than every, or
// at an unknown time.
func pullDue(image string, every time.Duration) bool {
	p, err := pullRecord(image)
	if err != nil {
		return true
	}
	st, err := os.Stat(p)
	return err != nil || time.Since(st.ModTime()) >= every
}

// PushService pushes the image a service builds, under its own name and every
// build tag. Like Docker it leaves alone services that build nothing, whose
// images are someone else's, and those with no image name to push to.
// ignoreMissing skips images that are not here instead of failing.
func (r *Runner) PushService(ctx context.Context, s types.ServiceConfig, quiet, ignoreMissing bool) error {
	if s.Build == nil {
		return nil
	}
	if s.Image == "" {
		r.Console.Warn("service %s: not pushed, because it has no image name", s.Name)
		return nil
	}
	var failed error
	pushed := map[string]bool{}
	for _, ref := range append([]string{s.Image}, s.Build.Tags...) {
		if pushed[ref] {
			continue
		}
		pushed[ref] = true
		if ignoreMissing {
			if ok, err := r.Engine.HasImage(ctx, ref); err != nil {
				return err
			} else if !ok {
				r.Console.Warn("image %s is not available locally and was not pushed", ref)
				continue
			}
		}
		if !quiet {
			r.Console.Info(" %s Pushing %s", r.Console.Paint("36", "⠿"), ref)
		}
		if err := r.Engine.Push(ctx, ref, quiet, r.Console.Err, r.Console.Err); err != nil {
			r.Console.Fail("Image", ref, "Pushing", err)
			failed = errors.Join(failed, err)
			continue
		}
		r.Console.Step("Image", ref, "Pushed")
	}
	return failed
}

// BuildService builds a service's image with `container build`.
func (r *Runner) BuildService(ctx context.Context, s types.ServiceConfig, o ImageOptions) error {
	b := s.Build
	if b == nil {
		return nil
	}
	image := project.ImageName(r.Project, s)
	ctxDir := b.Context
	if ctxDir == "" {
		ctxDir = "."
	}
	if !filepath.IsAbs(ctxDir) {
		ctxDir = filepath.Join(r.Project.WorkingDir, ctxDir)
	}
	if _, ok := project.ParseGitRef(b.Context); ok && r.Remote != nil {
		dir, err := r.Remote.Checkout(ctx, b.Context)
		if err != nil {
			return fmt.Errorf("service %s: build context: %w", s.Name, err)
		}
		ctxDir = dir
	} else if strings.Contains(b.Context, "://") || strings.HasPrefix(b.Context, "git@") {
		return fmt.Errorf("service %s: build context %s is not supported; use a directory or a Git repository", s.Name, b.Context)
	}
	args := []string{"--tag", image}
	if b.DockerfileInline != "" {
		df, err := r.writeStateFile("dockerfile", s.Name, b.DockerfileInline)
		if err != nil {
			return fmt.Errorf("service %s: %w", s.Name, err)
		}
		args = append(args, "--file", df)
	} else if b.Dockerfile != "" {
		df := b.Dockerfile
		if !filepath.IsAbs(df) {
			df = filepath.Join(ctxDir, df)
		}
		args = append(args, "--file", df)
	}
	for _, k := range slices.Sorted(maps.Keys(b.Args)) {
		if v := b.Args[k]; v != nil {
			args = append(args, "--build-arg", k+"="+*v)
		}
	}
	if b.Target != "" {
		args = append(args, "--target", b.Target)
	}
	for _, platform := range b.Platforms {
		args = append(args, "--platform", platform)
	}
	if len(b.Platforms) == 0 && s.Platform != "" {
		args = append(args, "--platform", s.Platform)
	}
	if b.NoCache || o.NoCache {
		args = append(args, "--no-cache")
	}
	// Builds resolve names through the builder VM, which uses the same
	// gateway resolver, so the default nameservers apply there too.
	for _, d := range r.Engine.DefaultDNS(ctx, "default") {
		args = append(args, "--dns", d)
	}
	if b.Pull || o.PullBuild {
		args = append(args, "--pull")
	}
	for _, k := range slices.Sorted(maps.Keys(b.Labels)) {
		args = append(args, "--label", k+"="+b.Labels[k])
	}
	for _, sec := range b.Secrets {
		src, err := r.fileObjectSource(types.FileObjectConfig(r.Project.Secrets[sec.Source]), sec.Source, "secret")
		if err != nil {
			return fmt.Errorf("service %s: build %w", s.Name, err)
		}
		id := sec.Target
		if id == "" {
			id = sec.Source
		}
		args = append(args, "--secret", "id="+id+",src="+src)
	}
	if o.Memory != "" {
		args = append(args, "--memory", o.Memory)
	}
	for _, attr := range droppedBuildAttributes(b) {
		r.warnOnce(attr+":"+s.Name, "service %s: `%s` is not supported by the container runtime and is ignored", s.Name, attr)
	}
	if len(b.SSH) > 0 || o.SSH {
		args = append(args, "--ssh", "default")
	}
	if b.ShmSize > 0 {
		r.warnOnce("build-shm:"+s.Name, "service %s: build.shm_size is ignored", s.Name)
	}
	if len(b.CacheFrom)+len(b.CacheTo) > 0 {
		r.warnOnce("build-cache:"+s.Name, "service %s: build cache_from/cache_to are ignored", s.Name)
	}
	if len(b.AdditionalContexts) > 0 {
		r.warnOnce("build-ctx:"+s.Name, "service %s: build.additional_contexts are ignored", s.Name)
	}
	// `container build --quiet` hangs, confirmed through 1.6.1, so quiet builds discard the
	// output here instead of asking the runtime to suppress it.
	args = append(args, "--progress", "plain", ctxDir)
	r.Console.Info(" %s Building %s", r.Console.Paint("36", "⠿"), s.Name)
	var out io.Writer = r.Console.Err
	if o.Quiet {
		out = discard
	}
	if err := r.Engine.Build(ctx, out, out, args...); err != nil {
		r.Console.Fail("Image", image, "Building", err)
		return err
	}
	for _, tag := range b.Tags {
		if _, err := r.Engine.Mutate(ctx, "image", "tag", image, tag); err != nil {
			r.Console.Fail("Image", tag, "Tagging", err)
			return err
		}
	}
	r.Console.Step("Image", image, "Built")
	return nil
}

// BuildMemory renders a size such as 512m or 2g in the runtime's notation.
func BuildMemory(size string) (string, error) {
	var b types.UnitBytes
	if err := b.DecodeMapstructure(size); err != nil {
		return "", err
	}
	if b <= 0 {
		return "", fmt.Errorf("invalid size %q", size)
	}
	return megabytes(int64(b)), nil
}
