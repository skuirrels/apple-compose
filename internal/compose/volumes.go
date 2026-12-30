package compose

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/skuirrels/apple-compose/internal/engine"
	"github.com/skuirrels/apple-compose/internal/project"
)

// newVolume is a volume that was just created and the mount it is for.
type newVolume struct {
	name   string
	target string
	// noCopy leaves the volume empty, as volume.nocopy asks.
	noCopy bool
}

// volumeInitDir is where the volumes being prepared are mounted.
const volumeInitDir = "/.apple-compose-volume"

// volumeInitScript prepares fresh volumes the way Docker does. It takes three
// arguments per volume: where it is mounted, the directory it will be mounted
// over, and "copy" or "nocopy". The lost+found directory of the ext4 image
// goes; the volume receives the files the image holds at the target, and its
// root the ownership and mode of that directory, so images that run as a
// non-root user (SQL Server, for one) can write to it.
//
// It reports on stdout: "started" tells a script that failed from an image
// without a shell, "filled" that files were copied, "owner" that the ownership
// could not be set.
const volumeInitScript = `echo started
while [ $# -ge 3 ]; do
  v=$1 d=$2 mode=$3; shift 3
  rmdir "$v/lost+found" 2>/dev/null
  if [ "$mode" = copy ] && [ -d "$d" ]; then
    if [ -n "$(ls -A "$d/")" ]; then cp -a "$d/." "$v/" || exit 1; echo filled; fi
    { chown "$(stat -c %u:%g "$d/.")" "$v" && chmod "$(stat -c %a "$d/.")" "$v"; } || echo owner
  fi
done`

// initVolumes runs volumeInitScript on new volumes with the image that mounts
// them, as root, so nothing extra is pulled. Images without a shell fall back
// to a plain rmdir. filled reports whether any files were copied. A problem
// that leaves the volumes usable is returned as a warning; an error means they
// may hold part of the files and must not be kept.
func (r *Runner) initVolumes(ctx context.Context, image, platform string, vols []newVolume) (filled bool, warning string, err error) {
	if len(vols) == 0 || r.Engine.DryRun {
		return false, "", nil
	}
	if ok, err := r.Engine.HasImage(ctx, image); err != nil {
		return false, "", err
	} else if !ok {
		return false, fmt.Sprintf("image %s is not available, so the volume was not prepared", image), nil
	}
	helper := "apple-compose-init-" + slug()
	base := []string{"run", "--rm", "--name", helper, "--network", "none", "--no-dns", "--user", "0:0"}
	var scriptArgs, lostFound, copied []string
	for i, v := range vols {
		dir := fmt.Sprintf("%s/%d", volumeInitDir, i)
		base = append(base, "--mount", mountSpec("volume", v.name, dir, false))
		mode := "copy"
		if v.noCopy {
			mode = "nocopy"
		} else {
			copied = append(copied, v.target)
		}
		scriptArgs = append(scriptArgs, dir, v.target, mode)
		lostFound = append(lostFound, dir+"/lost+found")
	}
	if platform != "" {
		base = append(base, "--platform", platform)
	}
	base = base[:len(base):len(base)]
	args := append(append(base, "--entrypoint", "/bin/sh", image, "-c", volumeInitScript, "sh"), scriptArgs...)
	out, err := r.Engine.Mutate(ctx, args...)
	report := strings.Fields(string(out))
	has := func(word string) bool {
		for _, w := range report {
			if w == word {
				return true
			}
		}
		return false
	}
	if err == nil {
		if has("owner") {
			warning = fmt.Sprintf("could not take over the ownership image %s gives %s", image, strings.Join(copied, ", "))
		}
		return has("filled"), warning, nil
	}
	if ctx.Err() != nil || has("started") {
		// An interrupted helper may still hold the volumes.
		_ = r.Engine.Delete(context.WithoutCancel(ctx), []string{helper}, true)
		return false, "", fmt.Errorf("copying the files of image %s: %w", image, err)
	}
	args = append(append(base, "--entrypoint", "rmdir", image), lostFound...)
	if _, err := r.Engine.Mutate(ctx, args...); err != nil {
		if ctx.Err() != nil {
			return false, "", ctx.Err()
		}
		return false, fmt.Sprintf("could not remove lost+found or copy the files of image %s (%v); images that require an empty data directory, such as postgres, may refuse to initialise", image, err), nil
	}
	if len(copied) > 0 {
		warning = fmt.Sprintf("image %s has no shell, so any files it holds at %s were not copied into the volume", image, strings.Join(copied, ", "))
	}
	return false, warning, nil
}

// volumeUser is a service that mounts a named volume.
type volumeUser struct {
	service types.ServiceConfig
	volume  newVolume
}

// volumeUsers lists the mounts of a named volume in the order the services
// start.
func (r *Runner) volumeUsers(key, name string) []volumeUser {
	var out []volumeUser
	for _, svc := range serviceOrder(r.Project, r.Project.ServiceNames()) {
		s, _ := r.Project.GetService(svc)
		for _, v := range s.Volumes {
			if v.Type == "volume" && v.Source == key {
				out = append(out, volumeUser{s, newVolume{name: name, target: v.Target, noCopy: noCopy(v)}})
			}
		}
	}
	return out
}

// mountedByDisabled reports whether a service outside the current selection
// mounts the volume.
func (r *Runner) mountedByDisabled(key string) bool {
	for _, s := range r.Project.DisabledServices {
		for _, v := range s.Volumes {
			if v.Type == "volume" && v.Source == key {
				return true
			}
		}
	}
	return false
}

func noCopy(v types.ServiceVolumeConfig) bool { return v.Volume != nil && v.Volume.NoCopy }

// fillNamedVolume prepares a new named volume. As in Docker, each service that
// mounts it may fill it for as long as it is still empty.
func (r *Runner) fillNamedVolume(ctx context.Context, name string, users []volumeUser) error {
	var warnings []string
	for _, u := range users {
		filled, warning, err := r.initVolumes(ctx, project.ImageName(r.Project, u.service), u.service.Platform, []newVolume{u.volume})
		if err != nil {
			return r.discardVolumes(ctx, []newVolume{u.volume}, fmt.Errorf("volume %s: %w", name, err))
		}
		if warning != "" {
			warnings = append(warnings, warning)
		}
		if filled {
			return nil
		}
	}
	for _, w := range warnings {
		r.warnOnce("volinit:"+name+w, "volume %s: %s", name, w)
	}
	return nil
}

// planAnonymousVolumes names a volume for each of the service's unnamed ones
// that has none in kept. It returns every anonymous volume by mount target,
// and the ones still to be created.
func planAnonymousVolumes(s types.ServiceConfig, kept map[string]string) (map[string]string, []newVolume) {
	all := map[string]string{}
	var fresh []newVolume
	for _, v := range s.Volumes {
		if v.Type != "volume" || v.Source != "" {
			continue
		}
		target := path.Clean(v.Target)
		if kept[target] != "" {
			all[target] = kept[target]
			continue
		}
		name := engine.NewVolumeName()
		all[target] = name
		fresh = append(fresh, newVolume{name: name, target: v.Target, noCopy: noCopy(v)})
	}
	return all, fresh
}

// createAnonymousVolumes creates and prepares planned volumes, or leaves none
// of them behind.
func (r *Runner) createAnonymousVolumes(ctx context.Context, s types.ServiceConfig, vols []newVolume) error {
	for i, v := range vols {
		if err := r.Engine.CreateVolume(ctx, v.name, map[string]string{engine.LabelAnonymousVolume: ""}, nil); err != nil {
			return r.discardVolumes(ctx, vols[:i], fmt.Errorf("service %s: volume for %s: %w", s.Name, v.target, err))
		}
	}
	_, warning, err := r.initVolumes(ctx, project.ImageName(r.Project, s), s.Platform, vols)
	if err != nil {
		return r.discardVolumes(ctx, vols, fmt.Errorf("service %s: anonymous volumes: %w", s.Name, err))
	}
	if warning != "" {
		r.warnOnce("volinit:"+s.Name+warning, "service %s: anonymous volumes: %s", s.Name, warning)
	}
	return nil
}

// discardVolumes deletes volumes created moments ago whose use failed with
// cause, so the next attempt starts afresh, and returns cause.
func (r *Runner) discardVolumes(ctx context.Context, vols []newVolume, cause error) error {
	for _, v := range vols {
		if err := r.Engine.DeleteVolume(context.WithoutCancel(ctx), v.name); err != nil && !engine.IsNotFound(err) {
			cause = errors.Join(cause, fmt.Errorf("volume %s is incomplete and could not be removed; delete it before trying again: %w", v.name, err))
		}
	}
	return cause
}
