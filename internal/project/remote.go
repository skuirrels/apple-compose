package project

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// GitRef is a Git source as Docker writes it: a repository, optionally
// followed by #ref, #ref:directory or #:directory.
type GitRef struct {
	Repo, Ref, Dir string
}

// ParseGitRef recognises Git sources: git@host:path, git:// and ssh:// URLs,
// http(s) URLs whose path ends in .git, and github.com/owner/repo.
func ParseGitRef(s string) (GitRef, bool) {
	repo, frag, _ := strings.Cut(s, "#")
	switch {
	case strings.HasPrefix(repo, "git@") && strings.Contains(repo, ":"):
	case strings.HasPrefix(repo, "git://"), strings.HasPrefix(repo, "ssh://"):
	case (strings.HasPrefix(repo, "https://") || strings.HasPrefix(repo, "http://")) && strings.HasSuffix(repo, ".git"):
	case strings.HasPrefix(repo, "github.com/") && strings.Count(strings.Trim(repo, "/"), "/") == 2:
		repo = "https://" + repo
	default:
		return GitRef{}, false
	}
	ref, dir, _ := strings.Cut(frag, ":")
	return GitRef{Repo: repo, Ref: ref, Dir: dir}, true
}

// GitLoader fetches Git sources into a cache directory. It serves compose-go
// as a resource loader and builds whose context is a repository.
type GitLoader struct {
	// Cache is where checkouts are kept, one directory per commit.
	Cache string

	mu sync.Mutex
	// dirs maps a source to its local directory for this process.
	dirs map[string]string
	used []string
}

// Used lists the sources this process has read, so a command can ask before
// acting on them.
func (g *GitLoader) Used() []string {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.used)
}

// Accept reports whether path is a Git source.
func (g *GitLoader) Accept(path string) bool {
	_, ok := ParseGitRef(path)
	return ok
}

// Load returns the local path of the compose file at a Git source.
func (g *GitLoader) Load(ctx context.Context, path string) (string, error) {
	local, err := g.Checkout(ctx, path)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(local)
	if err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	if !st.IsDir() {
		return local, nil
	}
	for _, name := range []string{"compose.yaml", "compose.yml", "docker-compose.yml", "docker-compose.yaml"} {
		if f := filepath.Join(local, name); Exists(f) {
			return f, nil
		}
	}
	return "", fmt.Errorf("%s: no compose file found", path)
}

// Dir returns the directory of a source, or of a path Load returned.
func (g *GitLoader) Dir(path string) string {
	g.mu.Lock()
	local, ok := g.dirs[path]
	g.mu.Unlock()
	if !ok {
		local = path
	}
	if st, err := os.Stat(local); err == nil && st.IsDir() {
		return local
	}
	return filepath.Dir(local)
}

// Checkout fetches a Git source and returns the local path it names.
func (g *GitLoader) Checkout(ctx context.Context, source string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if d, ok := g.dirs[source]; ok {
		return d, nil
	}
	ref, ok := ParseGitRef(source)
	if !ok {
		return "", fmt.Errorf("%s is not a Git source", source)
	}
	// Both reach git's command line, where a leading dash would be an option.
	if strings.HasPrefix(ref.Repo, "-") || strings.HasPrefix(ref.Ref, "-") {
		return "", fmt.Errorf("invalid Git source %q", source)
	}
	commit, err := resolveCommit(ctx, ref)
	if err != nil {
		return "", fmt.Errorf("%s: %w", source, err)
	}
	sum := sha256.Sum256([]byte(ref.Repo))
	dir := filepath.Join(g.Cache, hex.EncodeToString(sum[:8])+"-"+commit)
	if !Exists(dir) {
		if err := fetchCommit(ctx, ref, commit, dir); err != nil {
			return "", fmt.Errorf("%s: %w", source, err)
		}
	}
	local := dir
	if ref.Dir != "" {
		if !filepath.IsLocal(ref.Dir) {
			return "", fmt.Errorf("%s: directory %q is outside the repository", source, ref.Dir)
		}
		local = filepath.Join(dir, ref.Dir)
		// A link inside the repository must not lead out of it either.
		real, err := filepath.EvalSymlinks(local)
		if err != nil {
			return "", fmt.Errorf("%s: %w", source, err)
		}
		root, err := filepath.EvalSymlinks(dir)
		if err != nil {
			return "", err
		}
		if rel, err := filepath.Rel(root, real); err != nil || !filepath.IsLocal(rel) {
			return "", fmt.Errorf("%s: directory %q is outside the repository", source, ref.Dir)
		}
	}
	if g.dirs == nil {
		g.dirs = map[string]string{}
	}
	g.dirs[source] = local
	g.used = append(g.used, source)
	return local, nil
}

func isCommit(s string) bool {
	if len(s) != 40 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// resolveCommit asks the remote what a branch or tag points to.
func resolveCommit(ctx context.Context, ref GitRef) (string, error) {
	if isCommit(ref.Ref) {
		return ref.Ref, nil
	}
	name := ref.Ref
	if name == "" {
		name = "HEAD"
	}
	// ^{} is the commit behind an annotated tag.
	out, err := git(ctx, "", "ls-remote", "--", ref.Repo, name, name+"^{}")
	if err != nil {
		return "", err
	}
	found := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if sha, full, ok := strings.Cut(strings.TrimSpace(line), "\t"); ok && isCommit(sha) {
			found[full] = sha
		}
	}
	// ls-remote matches the end of a name, so feature/main answers to main.
	for _, full := range []string{name, "refs/heads/" + name, "refs/tags/" + name + "^{}", "refs/tags/" + name} {
		if sha := found[full]; sha != "" {
			return sha, nil
		}
	}
	return "", fmt.Errorf("no branch or tag %q", name)
}

// fetchCommit checks one commit out into dir, which appears only once it is
// complete.
func fetchCommit(ctx context.Context, ref GitRef, commit, dir string) error {
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dir), "fetch-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	for _, args := range [][]string{
		{"init", "--quiet"},
		{"fetch", "--quiet", "--depth", "1", "--", ref.Repo, commit},
		{"checkout", "--quiet", "FETCH_HEAD"},
	} {
		if _, err := git(ctx, tmp, args...); err != nil {
			return err
		}
	}
	if err := os.Rename(tmp, dir); err != nil && !Exists(dir) {
		return err
	}
	return nil
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	// Without a terminal prompt a private repository fails instead of hanging.
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			err = errors.New(msg)
		}
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return stdout.String(), nil
}

// ociLoader explains that compose files cannot be read from a registry;
// without it the reference would be taken for a local path.
type ociLoader struct{}

func (ociLoader) Accept(path string) bool { return strings.HasPrefix(path, "oci://") }

func (ociLoader) Load(_ context.Context, path string) (string, error) {
	return "", fmt.Errorf("%s: compose files published to a registry are not supported; use a Git source or a local copy", path)
}

func (ociLoader) Dir(path string) string { return path }
