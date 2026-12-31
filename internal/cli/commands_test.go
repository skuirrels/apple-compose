package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/skuirrels/apple-compose/internal/enginetest"
	"github.com/skuirrels/apple-compose/internal/project"
)

const cliProject = `
name: cliproj
services:
  web:
    image: alpine:3.20
    command: ["sleep", "100"]
`

// cliFixture points the CLI at a scripted runtime and a project of its own,
// so a command line can be followed all the way to the runtime arguments it
// produces.
func cliFixture(t *testing.T) (*enginetest.Fake, string) {
	t.Helper()
	f := enginetest.New(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(cliProject), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CONTAINER_BIN", f.Engine.Bin)
	t.Setenv("APPLE_COMPOSE_HOME", t.TempDir())
	t.Setenv("APPLE_COMPOSE_DNS", "runtime")
	t.Setenv("APPLE_COMPOSE_MEMORY", "runtime")
	t.Setenv("APPLE_COMPOSE_CPUS", "runtime")
	t.Setenv("APPLE_COMPOSE_IPV6_PORTS", "off")
	running := enginetest.ContainerJSON("cliproj-web-1", "web", "cliproj", "running", "10.0.0.2", "cliproj_default", nil)
	f.On("ls --format json", "["+running+"]", 0)
	f.On("inspect cliproj-web-1", "["+running+"]", 0)
	return f, dir
}

func TestCommandsReachTheRuntimeWithTheRightArguments(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"stop passes the timeout", []string{"stop", "-t", "5"}, "stop --time 5 cliproj-web-1"},
		{"kill passes the signal", []string{"kill", "-s", "SIGINT"}, "kill --signal SIGINT cliproj-web-1"},
		{"rm forces removal", []string{"rm", "-f", "-s"}, "delete --force cliproj-web-1"},
		{"exec reaches the container", []string{"exec", "-T", "web", "true"}, "exec --interactive cliproj-web-1 true"},
		{"logs pass the tail", []string{"logs", "--tail", "7"}, "logs -n 7 cliproj-web-1"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, dir := cliFixture(t)
			if code := Execute("test", append([]string{"--project-directory", dir}, c.args...)); code != 0 {
				t.Fatalf("exit %d, calls %v", code, f.Calls())
			}
			if !f.Called(c.want) {
				t.Fatalf("expected a call starting %q, got %v", c.want, f.Calls())
			}
		})
	}
}

func TestRmForceLeavesRunningContainersAlone(t *testing.T) {
	f, dir := cliFixture(t)
	if code := Execute("test", []string{"--project-directory", dir, "rm", "-f"}); code != 0 {
		t.Fatalf("exit %d, calls %v", code, f.Calls())
	}
	if f.Called("delete") || f.Called("stop") {
		t.Fatalf("-f only skips confirmation, it must not remove a running container: %v", f.Calls())
	}
}

func TestScaleRejectsMalformedValues(t *testing.T) {
	_, dir := cliFixture(t)
	if code := Execute("test", []string{"--project-directory", dir, "up", "--scale", "web"}); code == 0 {
		t.Fatal("a --scale without a count must fail")
	}
	if code := Execute("test", []string{"--project-directory", dir, "up", "--scale", "web=many"}); code == 0 {
		t.Fatal("a --scale with a non-numeric count must fail")
	}
}

func TestPsQuietListsContainerIDs(t *testing.T) {
	_, dir := cliFixture(t)
	stdout := os.Stdout
	rf, wf, _ := os.Pipe()
	os.Stdout = wf
	code := Execute("test", []string{"--project-directory", dir, "ps", "-q"})
	wf.Close()
	os.Stdout = stdout
	var out strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := rf.Read(buf)
		out.Write(buf[:n])
		if err != nil {
			break
		}
	}
	if code != 0 || strings.TrimSpace(out.String()) != "cliproj-web-1" {
		t.Fatalf("exit %d, output %q", code, out.String())
	}
}

func TestNewFlagsAndCommandsReachTheRuntime(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"stop", "-t", "0"}, "stop --time 0 cliproj-web-1"},
		{[]string{"exec", "--no-tty", "web", "true"}, "exec --interactive cliproj-web-1 true"},
		{[]string{"commit", "web", "img:1"}, "commit cliproj-web-1 img:1"},
		{[]string{"export", "-o", "/tmp/x.tar", "web"}, "export --output /tmp/x.tar cliproj-web-1"},
		{[]string{"stats", "--no-stream"}, "stats cliproj-web-1 --no-stream"},
		{[]string{"run", "--rm", "-T", "--cap-add", "NET_ADMIN", "--env-from-file", "f.env", "web", "true"}, "create"},
	} {
		t.Run(c.args[0], func(t *testing.T) {
			f, dir := cliFixture(t)
			code := Execute("test", append([]string{"--project-directory", dir}, c.args...))
			got := f.Call(c.want)
			if c.args[0] == "run" {
				if !strings.Contains(got, "--cap-add NET_ADMIN") || !strings.Contains(got, "--env-file") {
					t.Fatalf("create = %q", got)
				}
				return
			}
			if code != 0 || got == "" {
				t.Fatalf("exit %d, calls %v", code, f.Calls())
			}
		})
	}
}

func TestSettingsComeFromTheEnvironmentAndDotEnv(t *testing.T) {
	f, dir := cliFixture(t)
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("COMPOSE_REMOVE_ORPHANS=true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	orphan := enginetest.ContainerJSON("cliproj-old-1", "old", "cliproj", "running", "10.0.0.3", "cliproj_default", nil)
	f.On("ls --format json --all", "["+orphan+"]", 0)
	if code := Execute("test", []string{"--project-directory", dir, "up", "--no-start"}); code != 0 || !f.Called("delete --force cliproj-old-1") {
		t.Fatalf("exit %d, calls %v", code, f.Calls())
	}
	t.Setenv("COMPOSE_IGNORE_ORPHANS", "1")
	if code := Execute("test", []string{"--project-directory", dir, "up", "--no-start"}); code == 0 {
		t.Fatal("ignoring and removing orphans must be refused")
	}
}

func TestCompatibilityUsesUnderscores(t *testing.T) {
	f, dir := cliFixture(t)
	f.On("ls --format json", "[]", 0)
	f.On("inspect cliproj_web_1", "["+enginetest.ContainerJSON("cliproj_web_1", "web", "cliproj", "stopped", "", "cliproj_default", nil)+"]", 0)
	t.Cleanup(func() { project.Separator = "-" })
	if code := Execute("test", []string{"--project-directory", dir, "--compatibility", "up", "--no-start"}); code != 0 || !f.Called("create --name cliproj_web_1") {
		t.Fatalf("exit %d, calls %v", code, f.Calls())
	}
}

func TestConfigPrunesAndLocks(t *testing.T) {
	f, dir := cliFixture(t)
	writeProject(t, dir, "name: t\nservices:\n  web: {image: alpine, volumes: ['data:/a']}\nvolumes: {data: {}, more: {}}\n")
	digest := "sha256:" + strings.Repeat("a", 64)
	f.On("image inspect", `[{"id":"x","configuration":{"name":"x","descriptor":{"digest":"`+digest+`"}}}]`, 0)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"config", "--volumes"}, "data\n"},
		{[]string{"--all-resources", "config", "--volumes"}, "data\nmore\n"},
		{[]string{"config", "--lock-image-digests"}, "services:\n  web:\n    image: docker.io/library/alpine:latest@" + digest + "\n"},
	} {
		if out, code := executeOutput(t, append([]string{"--project-directory", dir}, c.args...)...); code != 0 || out != c.want {
			t.Errorf("%v: exit %d\n%s", c.args, code, out)
		}
	}
}
