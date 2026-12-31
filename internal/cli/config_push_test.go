package cli

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const secretProject = `
name: cliproj
services:
  web:
    image: "alpine:${TAG:-3}"
    environment:
      - API_KEY
      - "URL=https://${API_KEY}@example.test"
    env_file: [web.env]
    ports: ["${PORT}:80"]
    secrets: [token]
secrets:
  token:
    environment: API_KEY
`

const pushProject = `
name: cliproj
services:
  app:
    image: registry.test/app:1
    build:
      context: .
      tags: ["registry.test/app:latest", "registry.test/app:1"]
  local:
    build: .
  db:
    image: postgres:16
`

func writeProject(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func executeOutput(t *testing.T, args ...string) (string, int) {
	t.Helper()
	stdout := os.Stdout
	rf, wf, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan string)
	go func() {
		b, _ := io.ReadAll(rf)
		done <- string(b)
	}()
	os.Stdout = wf
	code := Execute("test", args)
	os.Stdout = stdout
	wf.Close()
	return <-done, code
}

func TestConfigNoInterpolateKeepsReferencesAndSecrets(t *testing.T) {
	_, dir := cliFixture(t)
	writeProject(t, dir, secretProject)
	if err := os.WriteFile(filepath.Join(dir, "web.env"), []byte("OTHER=hunter2file\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("API_KEY", "hunter2")
	t.Setenv("PORT", "8080")
	file := filepath.Join(dir, "out.yaml")
	for name, args := range map[string][]string{
		"yaml": {"config", "--no-interpolate"},
		"json": {"config", "--no-interpolate", "--format", "json"},
		"file": {"config", "--no-interpolate", "-o", file},
	} {
		out, code := executeOutput(t, append([]string{"--project-directory", dir}, args...)...)
		if name == "file" {
			b, _ := os.ReadFile(file)
			out = string(b)
		}
		if code != 0 {
			t.Fatalf("%s: exit %d", name, code)
		}
		if strings.Contains(out, "hunter2") {
			t.Errorf("%s: a resolved secret was printed:\n%s", name, out)
		}
		for _, want := range []string{"alpine:${TAG:-3}", "https://${API_KEY}@example.test", "${PORT}:80"} {
			if !strings.Contains(out, want) {
				t.Errorf("%s: %q missing from:\n%s", name, want, out)
			}
		}
		if name == "json" && !json.Valid([]byte(out)) {
			t.Errorf("invalid JSON:\n%s", out)
		}
	}
	if out, code := executeOutput(t, "--project-directory", dir, "config", "--no-interpolate", "--services"); code != 0 || out != "web\n" {
		t.Errorf("--services: exit %d, output %q", code, out)
	}
	if out, code := executeOutput(t, "--project-directory", dir, "config", "--no-interpolate", "--quiet"); code != 0 || out != "" {
		t.Errorf("--quiet: exit %d, output %q", code, out)
	}
	if out, code := executeOutput(t, "--project-directory", dir, "config"); code != 0 || !strings.Contains(out, "https://hunter2@example.test") {
		t.Errorf("plain config must still interpolate: exit %d\n%s", code, out)
	}
}

func pushes(calls []string) []string {
	var out []string
	for _, c := range calls {
		if strings.HasPrefix(c, "image push") {
			out = append(out, c)
		}
	}
	return out
}

func TestPushSendsOnlyBuiltImagesAndTheirTags(t *testing.T) {
	want := []string{"image push registry.test/app:1", "image push registry.test/app:latest"}
	for _, args := range [][]string{{"push"}, {"build", "--push"}} {
		f, dir := cliFixture(t)
		writeProject(t, dir, pushProject)
		if code := Execute("test", append([]string{"--project-directory", dir}, args...)); code != 0 {
			t.Fatalf("%v: exit %d, calls %v", args, code, f.Calls())
		}
		if got := pushes(f.Calls()); !slices.Equal(got, want) {
			t.Errorf("%v pushed %v, want %v", args, got, want)
		}
	}
	f, dir := cliFixture(t)
	writeProject(t, dir, pushProject)
	if code := Execute("test", []string{"--project-directory", dir, "build"}); code != 0 || len(pushes(f.Calls())) != 0 {
		t.Errorf("build without --push: exit %d, calls %v", code, f.Calls())
	}
}

func TestRefusedPushFails(t *testing.T) {
	for _, c := range []struct {
		args []string
		ok   bool
	}{
		{[]string{"push"}, false},
		{[]string{"build", "--push"}, false},
		{[]string{"push", "--ignore-push-failures"}, true},
	} {
		f, dir := cliFixture(t)
		writeProject(t, dir, pushProject)
		f.On("image push", "", 1)
		if code := Execute("test", append([]string{"--project-directory", dir}, c.args...)); (code == 0) != c.ok {
			t.Errorf("%v: exit %d, want success %v", c.args, code, c.ok)
		}
	}
}

func TestFailedBuildPushesNothing(t *testing.T) {
	f, dir := cliFixture(t)
	writeProject(t, dir, pushProject)
	f.On("build --tag cliproj-local", "", 1)
	if code := Execute("test", []string{"--project-directory", dir, "build", "--push"}); code == 0 {
		t.Fatal("a failed build must fail the command")
	}
	if got := pushes(f.Calls()); len(got) != 0 {
		t.Errorf("pushed %v after a failed build", got)
	}
}

func TestPullFetchesImagesThatCanAlsoBeBuilt(t *testing.T) {
	f, dir := cliFixture(t)
	writeProject(t, dir, "name: t\nservices:\n  app: {image: registry.test/app, build: .}\n  other: {image: registry.test/other}\n  local: {build: .}\n")
	f.On("image inspect", "Error: not found", 1)
	pull := []string{"--project-directory", dir, "pull"}
	if code := Execute("test", pull); code != 0 || !f.Called("image pull registry.test/app") || f.Called("build") {
		t.Fatalf("exit %d, calls %v", code, f.Calls())
	}
	f.Reset()
	f.On("image pull registry.test/app", "refused", 1)
	if code := Execute("test", pull); code == 0 || !f.Called("image pull registry.test/other") {
		t.Fatalf("exit %d, calls %v", code, f.Calls())
	}
	if code := Execute("test", append(pull, "--ignore-pull-failures")); code != 0 {
		t.Fatalf("--ignore-pull-failures: exit %d", code)
	}
}
