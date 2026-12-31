// Package project loads compose files into a compose-go Project the way
// Docker Compose does, so interpolation, .env handling, profiles, extends,
// include and multi-file merging behave identically.
package project

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/compose-spec/compose-go/v2/cli"
	"github.com/compose-spec/compose-go/v2/types"
)

// Compose label keys shared with Docker Compose so both tools understand each
// other's resources.
const (
	LabelProject         = "com.docker.compose.project"
	LabelService         = "com.docker.compose.service"
	LabelContainerNumber = "com.docker.compose.container-number"
	LabelOneOff          = "com.docker.compose.oneoff"
	LabelConfigHash      = "com.docker.compose.config-hash"
	LabelWorkingDir      = "com.docker.compose.project.working_dir"
	LabelConfigFiles     = "com.docker.compose.project.config_files"
	LabelEnvironmentFile = "com.docker.compose.project.environment_file"
	LabelNetwork         = "com.docker.compose.network"
	LabelVolume          = "com.docker.compose.volume"
	LabelVersion         = "com.docker.compose.version"
	LabelDependsOn       = "com.docker.compose.depends_on"
	LabelReplace         = "com.docker.compose.replace"
	LabelImage           = "com.docker.compose.image"
	LabelSlug            = "com.docker.compose.slug"
	LabelManagedBy       = "com.apple-compose.managed"
)

// Options select which compose files to load and how.
type Options struct {
	ConfigPaths []string
	ProjectName string
	WorkingDir  string
	EnvFiles    []string
	Profiles    []string
	// NoInterpolate leaves variable references such as ${TAG} as written.
	NoInterpolate bool
	// NoNormalize, NoConsistency, NoPathResolution and NoEnvResolution switch
	// off the loading steps they name, for `config`.
	NoNormalize, NoConsistency, NoPathResolution, NoEnvResolution bool
	// DiscardEnvFiles drops env_file once it is resolved into environment, as
	// Docker's `config` renders it.
	DiscardEnvFiles bool
	// Remote resolves Git sources of compose files; nil leaves them unsupported.
	Remote *GitLoader
}

// Separator joins the parts of container and image names. Docker's
// --compatibility mode uses the underscore of Compose v1.
var Separator = "-"

// projectOptions turns o into compose-go's loader options.
func projectOptions(o Options) (*cli.ProjectOptions, error) {
	fns := []cli.ProjectOptionsFn{
		cli.WithOsEnv,
		cli.WithEnvFiles(o.EnvFiles...),
		cli.WithDotEnv,
		cli.WithConfigFileEnv,
		cli.WithDefaultConfigPath,
		// The compose file may have been found somewhere other than the
		// current directory, with a .env of its own beside it.
		cli.WithEnvFiles(o.EnvFiles...),
		cli.WithDotEnv,
		cli.WithDefaultProfiles(o.Profiles...),
		cli.WithInterpolation(!o.NoInterpolate),
		cli.WithResolvedPaths(!o.NoPathResolution),
		cli.WithNormalization(!o.NoNormalize),
		cli.WithConsistency(!o.NoConsistency),
	}
	if o.NoEnvResolution {
		fns = append(fns, cli.WithoutEnvironmentResolution)
	}
	if o.DiscardEnvFiles {
		fns = append(fns, cli.WithDiscardEnvFile)
	}
	// Loaders are asked in order, and must be known before the paths are read.
	loaders := []cli.ProjectOptionsFn{cli.WithResourceLoader(ociLoader{})}
	if o.Remote != nil {
		loaders = append(loaders, cli.WithResourceLoader(o.Remote))
	}
	fns = append(loaders, fns...)
	if o.WorkingDir != "" {
		fns = append([]cli.ProjectOptionsFn{cli.WithWorkingDirectory(o.WorkingDir)}, fns...)
	}
	if o.ProjectName != "" {
		fns = append(fns, cli.WithName(o.ProjectName))
	}
	return cli.NewProjectOptions(o.ConfigPaths, fns...)
}

// LoadModel reads the merged compose files as a plain tree with variable
// references left as written. A types.Project cannot hold those: a port of
// "${PORT}" is not a number.
func LoadModel(ctx context.Context, o Options) (map[string]any, error) {
	o.NoInterpolate = true
	opts, err := projectOptions(o)
	if err != nil {
		return nil, err
	}
	return opts.LoadModel(ctx)
}

// Environment returns the variables the project is interpolated with: the
// process environment and the env files.
func Environment(o Options) (types.Mapping, error) {
	opts, err := projectOptions(o)
	if err != nil {
		return nil, err
	}
	return opts.Environment, nil
}

// DotEnv returns the variables an invocation sees before any compose file is
// chosen: the process environment, then the env files, or the .env beside it.
func DotEnv(envFiles []string, workingDir string) (types.Mapping, error) {
	opts, err := cli.NewProjectOptions(nil, cli.WithWorkingDirectory(workingDir), cli.WithOsEnv, cli.WithEnvFiles(envFiles...), cli.WithDotEnv)
	if err != nil {
		return nil, err
	}
	return opts.Environment, nil
}

// Load reads the project described by o.
func Load(ctx context.Context, o Options, version string) (*types.Project, error) {
	opts, err := projectOptions(o)
	if err != nil {
		return nil, err
	}
	p, err := opts.LoadProject(ctx)
	if err != nil {
		return nil, err
	}
	for name, s := range p.Services {
		s.CustomLabels = map[string]string{
			LabelProject:     p.Name,
			LabelService:     name,
			LabelWorkingDir:  p.WorkingDir,
			LabelConfigFiles: strings.Join(p.ComposeFiles, ","),
			LabelOneOff:      "False",
			LabelVersion:     version,
		}
		if len(o.EnvFiles) > 0 {
			s.CustomLabels[LabelEnvironmentFile] = strings.Join(o.EnvFiles, ",")
		}
		p.Services[name] = s
	}
	return p, nil
}

// ContainerName returns the runtime id for a service replica.
func ContainerName(p *types.Project, s types.ServiceConfig, number int) string {
	if s.ContainerName != "" {
		return s.ContainerName
	}
	return strings.Join([]string{p.Name, s.Name, strconv.Itoa(number)}, Separator)
}

// OneOffName returns the runtime id for a `run` container.
func OneOffName(p *types.Project, s types.ServiceConfig, slug string) string {
	return strings.Join([]string{p.Name, s.Name, "run", slug}, Separator)
}

// NetworkName returns the runtime name of a project network key.
func NetworkName(p *types.Project, key string) (string, error) {
	n, ok := p.Networks[key]
	if !ok {
		return "", fmt.Errorf("service references undefined network %q", key)
	}
	if n.Name != "" {
		return n.Name, nil
	}
	return p.Name + "_" + key, nil
}

// VolumeName returns the runtime name of a project volume key.
func VolumeName(p *types.Project, key string) (string, error) {
	v, ok := p.Volumes[key]
	if !ok {
		return "", fmt.Errorf("service references undefined volume %q", key)
	}
	if v.Name != "" {
		return v.Name, nil
	}
	return p.Name + "_" + key, nil
}

// ImageName returns the image a service runs, defaulting to the name Docker
// Compose gives images built from a service without an explicit image.
func ImageName(p *types.Project, s types.ServiceConfig) string {
	if s.Image != "" {
		return s.Image
	}
	return p.Name + Separator + s.Name
}

// RelPath renders a path relative to the working directory when possible.
func RelPath(p *types.Project, path string) string {
	if rel, err := filepath.Rel(p.WorkingDir, path); err == nil && !strings.HasPrefix(rel, "..") {
		return rel
	}
	return path
}

// ServicesWithProfiles returns the services enabled after applying profiles,
// plus any named explicitly on the command line.
func Select(p *types.Project, names []string, withDeps bool) (*types.Project, error) {
	if len(names) == 0 {
		return p, nil
	}
	for _, n := range names {
		if _, err := p.GetService(n); err != nil {
			if _, derr := p.GetDisabledService(n); derr == nil {
				var err2 error
				p, err2 = p.WithServicesEnabled(n)
				if err2 != nil {
					return nil, err2
				}
				continue
			}
			return nil, fmt.Errorf("no such service: %s", n)
		}
	}
	if withDeps {
		return p.WithSelectedServices(names)
	}
	return p.WithSelectedServices(names, types.IgnoreDependencies)
}

// Exists reports whether a path exists.
func Exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// Service is an alias so callers need not import compose-go's types.
type Service = types.ServiceConfig
