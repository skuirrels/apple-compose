package compose

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"
)

// providerMessage is one line a provider writes to stdout.
type providerMessage struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

// providerMetadata describes the options a provider's commands take.
type providerMetadata struct {
	Up, Down struct {
		Parameters []struct {
			Name string `json:"name"`
		} `json:"parameters"`
	}
}

// findProvider locates a provider the way Docker does: a Docker CLI plugin
// called docker-<type>, or else a program of that name on PATH.
func findProvider(kind string) (string, error) {
	var dirs []string
	if d := os.Getenv("DOCKER_CONFIG"); d != "" {
		dirs = append(dirs, filepath.Join(d, "cli-plugins"))
	} else if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".docker", "cli-plugins"))
	}
	dirs = append(dirs, "/usr/local/lib/docker/cli-plugins", "/usr/local/libexec/docker/cli-plugins",
		"/opt/homebrew/lib/docker/cli-plugins", "/usr/lib/docker/cli-plugins", "/usr/libexec/docker/cli-plugins")
	if kind == "" || kind != filepath.Base(kind) {
		return "", fmt.Errorf("invalid provider type %q", kind)
	}
	for _, d := range dirs {
		p := filepath.Join(d, "docker-"+kind)
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	p, err := exec.LookPath(kind)
	if err != nil {
		return "", fmt.Errorf("provider %q was not found, neither as a Docker CLI plugin nor on PATH", kind)
	}
	return p, nil
}

// runProvider runs a provider service's `up` or `down`, following Docker's
// protocol: JSON messages on stdout, of which setenv hands variables to the
// services that depend on this one.
func (r *Runner) runProvider(ctx context.Context, s types.ServiceConfig, command string) error {
	path, err := findProvider(s.Provider.Type)
	if err != nil {
		return fmt.Errorf("service %s: %w", s.Name, err)
	}
	env := r.Project.Environment.Values()
	accepts := func(string) bool { return true }
	if !r.Engine.DryRun {
		meta := exec.CommandContext(ctx, path, "compose", "metadata")
		meta.Env = env
		var md providerMetadata
		if out, err := meta.Output(); err == nil && json.Unmarshal(out, &md) == nil {
			params := md.Up.Parameters
			if command == "down" {
				params = md.Down.Parameters
			}
			if len(md.Up.Parameters)+len(md.Down.Parameters) > 0 {
				accepts = func(name string) bool {
					for _, p := range params {
						if p.Name == name {
							return true
						}
					}
					return false
				}
			}
		}
	}
	args := []string{"compose", "--project-name=" + r.Project.Name, command}
	for _, k := range slices.Sorted(maps.Keys(s.Provider.Options)) {
		if !accepts(k) {
			continue
		}
		for _, v := range s.Provider.Options[k] {
			args = append(args, "--"+k+"="+v)
		}
	}
	args = append(args, s.Name)
	if r.Engine.DryRun {
		// The options may hold credentials, so only the call is shown.
		r.Console.Info("[dry-run] %s compose %s %s", filepath.Base(path), command, s.Name)
		return nil
	}
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = env
	cmd.Stderr = r.Console.Err
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("service %s: provider %s: %w", s.Name, s.Provider.Type, err)
	}
	var reported error
	vars := map[string]string{}
	sc := bufio.NewScanner(stdout)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var m providerMessage
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			reported = errors.Join(reported, errors.New("invalid output; expected JSON messages"))
			continue
		}
		switch m.Type {
		case "info":
			r.Console.Info(" %s %s: %s", r.Console.Paint("36", "⠿"), s.Name, m.Message)
		case "error":
			reported = errors.Join(reported, errors.New(m.Message))
		case "setenv", "rawsetenv":
			k, v, ok := strings.Cut(m.Message, "=")
			if !ok {
				reported = errors.Join(reported, errors.New("invalid setenv message; expected KEY=VALUE"))
				continue
			}
			if m.Type == "setenv" {
				k = strings.ToUpper(s.Name) + "_" + k
			}
			vars[k] = v
		}
	}
	if err := sc.Err(); err != nil {
		// Let the provider finish rather than block on a full pipe.
		_ = stdout.Close()
		reported = errors.Join(reported, err)
	}
	if err := cmd.Wait(); err != nil {
		reported = errors.Join(reported, err)
	}
	if reported != nil {
		err := fmt.Errorf("service %s: provider %s: %w", s.Name, s.Provider.Type, reported)
		r.Console.Fail("Service", s.Name, "Providing", reported)
		return err
	}
	r.injectedMu.Lock()
	defer r.injectedMu.Unlock()
	if r.injected == nil {
		r.injected = map[string]map[string]string{}
	}
	r.injected[s.Name] = vars
	r.Console.Step("Service", s.Name, map[string]string{"up": "Provided", "down": "Removed"}[command])
	return nil
}

// withInjected returns s with the variables of the providers it depends on.
func (r *Runner) withInjected(s types.ServiceConfig) types.ServiceConfig {
	r.injectedMu.Lock()
	defer r.injectedMu.Unlock()
	var env types.MappingWithEquals
	for _, dep := range slices.Sorted(maps.Keys(s.DependsOn)) {
		for k, v := range r.injected[dep] {
			if env == nil {
				env = types.MappingWithEquals{}
				maps.Copy(env, s.Environment)
			}
			env[k] = &v
		}
	}
	if env != nil {
		s.Environment = env
	}
	return s
}
