package project

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseGitRef(t *testing.T) {
	for in, want := range map[string]GitRef{
		"https://github.com/o/r.git":            {Repo: "https://github.com/o/r.git"},
		"https://github.com/o/r.git#main:sub/x": {"https://github.com/o/r.git", "main", "sub/x"},
		"git@github.com:o/r.git#:sub":           {"git@github.com:o/r.git", "", "sub"},
		"github.com/o/r#v1":                     {"https://github.com/o/r", "v1", ""},
	} {
		if got, ok := ParseGitRef(in); !ok || got != want {
			t.Errorf("ParseGitRef(%q) = %+v %v", in, got, ok)
		}
	}
	for _, in := range []string{"./dir", "/abs/r.git", "https://example.com/compose.yaml", "github.com/o", "compose.yaml"} {
		if _, ok := ParseGitRef(in); ok {
			t.Errorf("%q is not a Git source", in)
		}
	}
}

// gitRepo makes a repository reachable under an https URL, without a network.
func gitRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	config := filepath.Join(t.TempDir(), "gitconfig")
	const url = "https://example.invalid/repo.git"
	if err := os.WriteFile(config, []byte("[url \"file://"+dir+"\"]\n\tinsteadOf = "+url+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", config)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"}, {"add", "."},
		{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "x"}, {"branch", "feature/main"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	return url
}

func TestGitInclude(t *testing.T) {
	url := gitRepo(t, map[string]string{"sub/compose.yaml": "services:\n  remote:\n    build: ./app\n", "sub/app/Dockerfile": "FROM scratch\n"})
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("name: t\ninclude: ['"+url+"#main:sub']\nservices:\n  web: {image: x}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	g := &GitLoader{Cache: t.TempDir()}
	p, err := Load(context.Background(), Options{WorkingDir: dir, Remote: g}, "v")
	if err != nil {
		t.Fatal(err)
	}
	s, err := p.GetService("remote")
	if err != nil || !Exists(filepath.Join(s.Build.Context, "Dockerfile")) {
		t.Fatalf("the included build context must be local: %+v %v", s.Build, err)
	}
	if used := g.Used(); len(used) != 1 || !strings.Contains(used[0], url) {
		t.Fatalf("used = %v", used)
	}
}

func TestGitCheckoutRefusals(t *testing.T) {
	url := gitRepo(t, map[string]string{"a": "b"})
	g := &GitLoader{Cache: t.TempDir()}
	for _, src := range []string{url + "#main:../..", url + "#nope", url + "#--upload-pack=x", url + "#main:missing"} {
		if dir, err := g.Checkout(context.Background(), src); err == nil {
			t.Errorf("%s must fail, got %s", src, dir)
		}
	}
}

func TestRegistryIncludeIsExplained(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("name: t\ninclude: ['oci://example.com/x']\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(context.Background(), Options{WorkingDir: dir}, "v"); err == nil || !strings.Contains(err.Error(), "published to a registry") {
		t.Fatalf("err = %v", err)
	}
}

func TestProfilesFromEnvFile(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{
		".env": "COMPOSE_PROFILES=dbg\n", "compose.yaml": "name: t\nservices:\n  web: {image: x}\n  d: {image: x, profiles: [dbg]}\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p, err := Load(context.Background(), Options{WorkingDir: dir}, "v")
	if err != nil || len(p.Services) != 2 {
		t.Fatalf("%v %v", p.ServiceNames(), err)
	}
}
