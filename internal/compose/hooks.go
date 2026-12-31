package compose

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/skuirrels/apple-compose/internal/engine"
	"github.com/skuirrels/apple-compose/internal/project"
)

// runHooks runs post_start or pre_stop commands in a running container, one
// after the other, stopping at the first that fails.
func (r *Runner) runHooks(ctx context.Context, id, kind string, hooks []types.ServiceHook) error {
	for _, h := range hooks {
		if h.Privileged {
			r.warnOnce(kind+"-privileged:"+id, "%s: %s: privileged is ignored by the container runtime", id, kind)
		}
		o := engine.ExecOptions{User: h.User, WorkDir: h.WorkingDir}
		for _, k := range slices.Sorted(maps.Keys(h.Environment)) {
			if v := h.Environment[k]; v != nil {
				o.Env = append(o.Env, k+"="+*v)
			}
		}
		code, err := r.Engine.Exec(ctx, id, o, h.Command, nil, r.Console.Err, r.Console.Err)
		if err == nil && code != 0 {
			err = fmt.Errorf("exit status %d", code)
		}
		if err != nil {
			return fmt.Errorf("container %s: %s hook: %w", id, kind, err)
		}
	}
	return nil
}

// preStop runs the pre_stop hooks of containers about to be stopped. One that
// fails is reported, but does not keep its container running.
func (r *Runner) preStop(ctx context.Context, cs []engine.Container) {
	for _, c := range cs {
		if c.Label(project.LabelOneOff) == "True" {
			continue
		}
		s, err := r.Project.GetService(c.Label(project.LabelService))
		if err != nil {
			continue
		}
		if err := r.runHooks(ctx, c.ID, "pre_stop", s.PreStop); err != nil {
			r.Console.Warn("%v", err)
		}
	}
}
