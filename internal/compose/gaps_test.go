package compose

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/skuirrels/apple-compose/internal/project"
	"github.com/skuirrels/apple-compose/internal/ui"
)

func TestRestartPolicyPrefersDeploy(t *testing.T) {
	policy := func(cond string, attempts *uint64) *types.DeployConfig {
		return &types.DeployConfig{RestartPolicy: &types.RestartPolicy{Condition: cond, MaxAttempts: attempts}}
	}
	for _, c := range []struct {
		s    types.ServiceConfig
		want string
	}{
		{types.ServiceConfig{Restart: "always"}, "always"},
		{types.ServiceConfig{Restart: "always", Deploy: &types.DeployConfig{}}, "always"},
		{types.ServiceConfig{Restart: "always", Deploy: policy("none", nil)}, "no"},
		{types.ServiceConfig{Deploy: policy("", nil)}, "no"},
		{types.ServiceConfig{Deploy: policy("any", nil)}, "always"},
		{types.ServiceConfig{Deploy: policy("unless-stopped", nil)}, "unless-stopped"},
		{types.ServiceConfig{Deploy: policy("on-failure", nil)}, "on-failure"},
		{types.ServiceConfig{Deploy: policy("on-failure", ptr(uint64(3)))}, "on-failure:3"},
	} {
		if got := restartPolicy(c.s); got != c.want {
			t.Errorf("restartPolicy(%+v) = %q, want %q", c.s, got, c.want)
		}
	}
}

func TestRestartFollowsOnlyRestartDependenciesTransitively(t *testing.T) {
	r, f, _ := upFixture(t, `
name: t
services:
  db: {image: x}
  api: {image: x, depends_on: {db: {condition: service_started, restart: true}}}
  web: {image: x, depends_on: {api: {condition: service_started, restart: true}}}
  other: {image: x, depends_on: [db]}
`, "t-db-1", "t-api-1", "t-web-1", "t-other-1")
	f.On("ls --format json", "["+running("t-db-1", "db", "t", nil)+","+running("t-api-1", "api", "t", nil)+","+
		running("t-web-1", "web", "t", nil)+","+running("t-other-1", "other", "t", nil)+"]", 0)
	if err := r.Restart(context.Background(), []string{"db"}, ptr(time.Duration(0)), false); err != nil {
		t.Fatal(err)
	}
	if got := f.Call("stop"); got != "stop --time 0 t-web-1 t-api-1 t-db-1" {
		t.Fatalf("stop = %q", got)
	}
}

func TestUpRestartsDependentsOfARecreatedService(t *testing.T) {
	r, f, errBuf := upFixture(t, `
name: t
services:
  db: {image: docker.io/library/alpine:3.20}
  web: {image: docker.io/library/alpine:3.20, depends_on: {db: {condition: service_started, restart: true}}}
  other: {image: docker.io/library/alpine:3.20, depends_on: [db]}
`, "t-db-1", "t-web-1", "t-other-1")
	kept := func(name string) map[string]string {
		return map[string]string{project.LabelConfigHash: hashOf(t, r, name)}
	}
	f.On("ls --format json --all", "["+running("t-db-1", "db", "t", map[string]string{project.LabelConfigHash: "old"})+","+
		running("t-web-1", "web", "t", kept("web"))+","+running("t-other-1", "other", "t", kept("other"))+"]", 0)
	if _, err := r.Up(context.Background(), UpOptions{Detach: true}); err != nil {
		t.Fatalf("%v\n%s", err, errBuf)
	}
	if !f.Called("stop --time 10 t-web-1") || !f.Called("start t-web-1") {
		t.Fatalf("web must be restarted: %v", f.Calls())
	}
	if f.Called("stop --time 10 t-other-1") || f.Called("start t-other-1") || f.Called("delete --force t-web-1") {
		t.Fatalf("other must be left alone, and web kept: %v", f.Calls())
	}
}

func TestDownVolumesRemovesAnonymousVolumes(t *testing.T) {
	r, f, errBuf := upFixture(t, "name: t\nservices:\n  db: {image: x}\n")
	c := strings.Replace(running("t-db-1", "db", "t", nil), `"publishedPorts"`,
		`"mounts":[{"destination":"/data","type":{"volume":{"name":"anon1"}}},{"destination":"/n","type":{"volume":{"name":"named"}}}],"publishedPorts"`, 1)
	f.On("ls --format json --all", "["+c+"]", 0)
	f.On("volume inspect anon1", `[{"id":"anon1","configuration":{"name":"anon1","labels":{"com.apple.container.resource.anonymous":""}}}]`, 0)
	f.On("volume inspect named", `[{"id":"named","configuration":{"name":"named"}}]`, 0)
	f.On("volume ls", "[]", 0)
	if err := r.Down(context.Background(), DownOptions{}); err != nil {
		t.Fatal(err)
	}
	if f.Called("volume delete") {
		t.Fatalf("down without -v must keep volumes: %v", f.Calls())
	}
	if err := r.Down(context.Background(), DownOptions{Volumes: true}); err != nil {
		t.Fatalf("%v\n%s", err, errBuf)
	}
	if !f.Called("volume delete anon1") || f.Called("volume delete named") {
		t.Fatalf("only the anonymous volume may go: %v", f.Calls())
	}
}

const networkProject = `
name: t
services:
  web: {image: docker.io/library/alpine:3.20}
networks:
  default: {ipam: {config: [{subnet: 10.9.0.0/24}]}}
`

func networkJSON(hash string) string {
	return `[{"id":"t_default","configuration":{"name":"t_default","labels":{"com.docker.compose.project":"t","com.docker.compose.config-hash":"` + hash + `"}},"status":{"ipv4Subnet":"10.1.0.0/24"}}]`
}

func TestUpReplacesAChangedNetwork(t *testing.T) {
	r, f, errBuf := upFixture(t, networkProject, "t-web-1")
	f.OnSequence("network inspect", networkJSON("old"), networkJSON("new"))
	f.On("ls --format json --all", "["+running("t-web-1", "web", "t", map[string]string{project.LabelConfigHash: hashOf(t, r, "web")})+"]", 0)
	if _, err := r.Up(context.Background(), UpOptions{Detach: true}); err != nil {
		t.Fatalf("%v\n%s", err, errBuf)
	}
	last := -1
	for _, want := range []string{"stop --time 10 t-web-1", "delete --force t-web-1", "network delete t_default", "network create --subnet 10.9.0.0/24", "create ", "start t-web-1"} {
		i := indexOf(f.Calls(), want)
		if i <= last {
			t.Fatalf("%q missing or out of order: %v", want, f.Calls())
		}
		last = i
	}
}

func TestChangedNetworkInUseElsewhereFailsBeforeAnythingIsRemoved(t *testing.T) {
	r, f, _ := upFixture(t, networkProject, "t-web-1")
	f.On("network inspect", networkJSON("old"), 0)
	f.On("ls --format json --all", "["+running("t-web-1", "web", "t", nil)+","+
		strings.ReplaceAll(running("x-app-1", "app", "x", nil), "x_default", "t_default")+"]", 0)
	_, err := r.Up(context.Background(), UpOptions{Detach: true})
	if err == nil || !strings.Contains(err.Error(), "x-app-1") {
		t.Fatalf("err = %v", err)
	}
	if f.Called("stop") || f.Called("delete") || f.Called("network delete") {
		t.Fatalf("nothing may be removed: %v", f.Calls())
	}
}

func TestUnchangedOrUnlabelledNetworkIsKept(t *testing.T) {
	r, f, errBuf := upFixture(t, networkProject)
	hash, err := networkHash(r.Project.Networks["default"])
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{hash, ""} {
		f.On("network inspect", networkJSON(h), 0)
		if got, err := r.replaceNetworks(context.Background(), nil, UpOptions{}); err != nil || len(got) != 0 {
			t.Fatalf("%v %v", got, err)
		}
	}
	if f.Called("network delete") || !strings.Contains(errBuf.String(), "not the 10.9.0.0/24") {
		t.Fatalf("calls %v, stderr %s", f.Calls(), errBuf)
	}
}

func TestHooksRunAroundTheContainersLife(t *testing.T) {
	yaml := `
name: t
services:
  web:
    image: docker.io/library/alpine:3.20
    post_start: [{command: ["warm", "up"], user: root, environment: {A: b}}]
    pre_stop: [{command: ["drain"]}]
`
	r, f, errBuf := upFixture(t, yaml, "t-web-1")
	f.OnSequence("ls --format json --all", "[]", "["+running("t-web-1", "web", "t", nil)+"]")
	if _, err := r.Up(context.Background(), UpOptions{Detach: true}); err != nil {
		t.Fatalf("%v\n%s", err, errBuf)
	}
	start, hook := indexOf(f.Calls(), "start t-web-1"), indexOf(f.Calls(), "exec --user root --env A=b t-web-1 warm up")
	if start < 0 || hook < start {
		t.Fatalf("post_start must run after the start: %v", f.Calls())
	}
	f.Reset()
	f.On("ls --format json", "["+running("t-web-1", "web", "t", nil)+"]", 0)
	f.On("exec t-web-1 drain", "", 1)
	if err := r.Stop(context.Background(), nil, nil); err != nil {
		t.Fatal(err)
	}
	drain, stop := indexOf(f.Calls(), "exec t-web-1 drain"), indexOf(f.Calls(), "stop")
	if drain < 0 || stop < drain || !strings.Contains(errBuf.String(), "pre_stop hook") {
		t.Fatalf("pre_stop must run before the stop, and its failure be reported: %v\n%s", f.Calls(), errBuf)
	}
}

func TestProviderInjectsItsVariables(t *testing.T) {
	bin := t.TempDir()
	log := filepath.Join(bin, "log")
	script := `#!/bin/sh
[ "$2" = metadata ] && exit 1
echo "$*" >> ` + log + `
echo '{"type":"info","message":"working"}'
echo '{"type":"setenv","message":"URL=db://x"}'
`
	if err := os.WriteFile(filepath.Join(bin, "fakeprovider"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	r, f, errBuf := upFixture(t, `
name: t
services:
  db: {provider: {type: fakeprovider, options: {size: big}}}
  web: {image: docker.io/library/alpine:3.20, depends_on: [db]}
`, "t-web-1")
	f.OnSequence("ls --format json --all", "[]", "["+running("t-web-1", "web", "t", nil)+"]")
	if _, err := r.Up(context.Background(), UpOptions{Detach: true}); err != nil {
		t.Fatalf("%v\n%s", err, errBuf)
	}
	if got := f.Call("create"); !strings.Contains(got, "DB_URL=db://x") {
		t.Fatalf("create = %q", got)
	}
	if err := r.Down(context.Background(), DownOptions{}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(log)
	if string(b) != "compose --project-name=t up --size=big db\ncompose --project-name=t down --size=big db\n" {
		t.Fatalf("provider calls:\n%s", b)
	}
}

func TestProviderFailureStopsUp(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "fakeprovider"), []byte("#!/bin/sh\necho '{\"type\":\"error\",\"message\":\"no quota\"}'\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	r, f, _ := upFixture(t, "name: t\nservices:\n  db: {provider: {type: fakeprovider}}\n  web: {image: docker.io/library/alpine:3.20, depends_on: [db]}\n")
	if _, err := r.Up(context.Background(), UpOptions{Detach: true}); err == nil || !strings.Contains(err.Error(), "no quota") {
		t.Fatalf("err = %v", err)
	}
	if f.Called("create") {
		t.Fatalf("web must not be created: %v", f.Calls())
	}
}

func TestPullPolicyRefresh(t *testing.T) {
	r, f, _ := upFixture(t, "name: t\nservices:\n  web: {image: docker.io/library/alpine:3.20, pull_policy: daily}\n")
	s, _ := r.Project.GetService("web")
	pulls := func() int {
		t.Helper()
		if err := r.EnsureImage(context.Background(), s, ImageOptions{}); err != nil {
			t.Fatal(err)
		}
		return countCalls(f.Calls(), "image pull")
	}
	if n := pulls(); n != 1 {
		t.Fatalf("an image of unknown age must be pulled, got %d pulls", n)
	}
	if n := pulls(); n != 1 {
		t.Fatalf("a fresh image must be kept, got %d pulls", n)
	}
	p, err := pullRecord("docker.io/library/alpine:3.20")
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-25 * time.Hour)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
	if n := pulls(); n != 2 {
		t.Fatalf("a stale image must be pulled again, got %d pulls", n)
	}
}

func TestImageHealthcheckIsMerged(t *testing.T) {
	root := t.TempDir()
	blobs := filepath.Join(root, "content", "blobs", "sha256")
	if err := os.MkdirAll(blobs, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, doc := range map[string]string{
		"abc": `{"config":{"digest":"sha256:cfg"}}`,
		"cfg": `{"config":{"Healthcheck":{"Test":["CMD-SHELL","test -f /ok"],"Interval":2000000000,"Retries":4}}}`,
	} {
		if err := os.WriteFile(filepath.Join(blobs, name), []byte(doc), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r, f, _ := upFixture(t, "name: t\nservices:\n  web: {image: x, healthcheck: {retries: 9}}\n  off: {image: x, healthcheck: {disable: true}}\n")
	f.On("image inspect", `[{"id":"x","configuration":{"name":"x","descriptor":{"digest":"sha256:abc"}}}]`, 0)
	f.On("system status", `{"paths":{"appRoot":"`+root+`"}}`, 0)
	web, _ := r.Project.GetService("web")
	spec, err := r.healthcheck(context.Background(), web)
	if err != nil || spec == nil || spec.interval != 2*time.Second || spec.retries != 9 {
		t.Fatalf("spec = %+v, %v", spec, err)
	}
	off, _ := r.Project.GetService("off")
	if spec, err := r.healthcheck(context.Background(), off); err != nil || spec != nil {
		t.Fatalf("disable must win: %+v, %v", spec, err)
	}
}

func TestRunNamesTheContainerHoldingAVolume(t *testing.T) {
	r, f, _ := upFixture(t, "name: t\nservices:\n  db: {image: x, volumes: ['data:/d']}\nvolumes: {data: {}}\n")
	c := strings.Replace(running("t-db-1", "db", "t", nil), `"publishedPorts"`, `"mounts":[{"destination":"/d","type":{"volume":{"name":"t_data"}}}],"publishedPorts"`, 1)
	f.On("ls --format json", "["+c+"]", 0)
	_, err := r.Run(context.Background(), RunOptions{Service: "db"})
	if err == nil || !strings.Contains(err.Error(), "t-db-1") || f.Called("create") {
		t.Fatalf("err = %v, calls %v", err, f.Calls())
	}
}

func TestAttachSelection(t *testing.T) {
	r, _, _ := upFixture(t, "name: t\nservices:\n  a: {image: x}\n  b: {image: x, attach: false}\n")
	if got := strings.Join(r.attachNames(UpOptions{}), ","); got != "a" {
		t.Fatalf("attach: false must be left out: %s", got)
	}
	if got := strings.Join(r.attachNames(UpOptions{Attach: []string{"b"}}), ","); got != "b" {
		t.Fatalf("--attach must win: %s", got)
	}
	out := &bytes.Buffer{}
	r.Console = &ui.Console{Out: out, Err: &bytes.Buffer{}}
	sink := r.newLogSink(UpOptions{NoLogPrefix: true})
	for _, s := range []string{"a", "b"} {
		_, _ = sink.Writer(s).Write([]byte("from " + s + "\n"))
	}
	if out.String() != "from a\n" {
		t.Fatalf("output = %q", out)
	}
}

func TestAbortOnContainerFailureIgnoresSuccess(t *testing.T) {
	r, _, _ := upFixture(t, twoServices)
	record := func(service string, code int, at time.Time) *startRecord {
		s, _ := r.Project.GetService(service)
		rec := &startRecord{service: s, exit: make(chan containerExit, 1)}
		rec.exit <- containerExit{code: code, at: at}
		return rec
	}
	now := time.Now()
	o := UpOptions{AbortOnFailure: true}
	if code, err := r.attachPhase(context.Background(), o, []*startRecord{record("db", 0, now), record("web", 3, now.Add(time.Second))}); err != nil || code != 3 {
		t.Fatalf("code=%d err=%v, want the failure's 3", code, err)
	}
	if code, err := r.attachPhase(context.Background(), o, []*startRecord{record("db", 0, now), record("web", 0, now)}); err != nil || code != 0 {
		t.Fatalf("code=%d err=%v, want 0 when nothing failed", code, err)
	}
}

func TestVolumesAndStats(t *testing.T) {
	r, f, _ := upFixture(t, "name: t\nservices:\n  web: {image: x, volumes: ['data:/d']}\n  db: {image: x}\nvolumes: {data: {}, more: {}}\n")
	out := &bytes.Buffer{}
	r.Console = &ui.Console{Out: out, Err: &bytes.Buffer{}}
	vol := func(name, proj string) string {
		return `{"id":"` + name + `","configuration":{"name":"` + name + `","driver":"local","labels":{"com.docker.compose.project":"` + proj + `"}}}`
	}
	f.On("volume ls", "["+vol("t_data", "t")+","+vol("t_more", "t")+","+vol("x_data", "x")+"]", 0)
	ctx := context.Background()
	if err := r.Volumes(ctx, nil, true, ""); err != nil || out.String() != "t_data\nt_more\n" {
		t.Fatalf("%v %q", err, out)
	}
	out.Reset()
	if err := r.Volumes(ctx, []string{"web"}, false, "{{.Driver}} {{.Name}}"); err != nil || out.String() != "local t_data\n" {
		t.Fatalf("%v %q", err, out)
	}

	out.Reset()
	if err := r.Stats(ctx, StatsOptions{NoStream: true}); err == nil || f.Called("stats") {
		t.Fatalf("no containers must not show every container's: %v", err)
	}
	f.On("ls --format json", "["+running("t-web-1", "web", "t", nil)+"]", 0)
	f.On("stats", `[{"id":"t-web-1","cpuUtilization":1.5,"memoryUsageBytes":1048576,"memoryLimitBytes":4194304,"numProcesses":3}]`, 0)
	if err := r.Stats(ctx, StatsOptions{NoStream: true, Format: "json"}); err != nil {
		t.Fatal(err)
	}
	var row StatsRow
	if err := json.Unmarshal(out.Bytes(), &row); err != nil || row.CPUPerc != "1.50%" || row.MemPerc != "25.00%" || row.PIDs != "3" {
		t.Fatalf("%v %s", err, out)
	}
}

func TestCopyReachesEveryReplica(t *testing.T) {
	r, f, _ := upFixture(t, "name: t\nservices:\n  web: {image: x}\n")
	f.On("ls --format json", "["+running("t-web-1", "web", "t", nil)+","+running("t-web-2", "web", "t", map[string]string{project.LabelContainerNumber: "2"})+"]", 0)
	ctx := context.Background()
	if err := r.Copy(ctx, "./f", "web:/f", CopyOptions{}); err != nil {
		t.Fatal(err)
	}
	if n := len(slices.DeleteFunc(f.Calls(), func(c string) bool { return !strings.Contains(c, ":/f") })); n != 2 {
		t.Fatalf("calls %v", f.Calls())
	}
	f.Reset()
	if err := r.Copy(ctx, "./f", "web:/f", CopyOptions{Index: 2}); err != nil {
		t.Fatal(err)
	}
	if n := len(slices.DeleteFunc(f.Calls(), func(c string) bool { return !strings.Contains(c, ":/f") })); n != 1 {
		t.Fatalf("calls %v", f.Calls())
	}
}

func TestRmAsksFirst(t *testing.T) {
	r, f, _ := upFixture(t, "name: t\nservices:\n  web: {image: x}\n")
	f.On("ls --format json --all", "["+stopped("t-web-1", "web", "t", nil)+"]", 0)
	var asked []string
	if err := r.Rm(context.Background(), nil, RmOptions{Confirm: func(n []string) (bool, error) { asked = n; return false, nil }}); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || f.Called("delete") {
		t.Fatalf("asked %v, calls %v", asked, f.Calls())
	}
}

func TestInlineDockerfileIsBuilt(t *testing.T) {
	r, f, _ := upFixture(t, "name: t\nservices:\n  web: {build: {context: ., dockerfile_inline: \"FROM alpine\\n\"}}\n")
	s, _ := r.Project.GetService("web")
	if err := r.BuildService(context.Background(), s, ImageOptions{Memory: "2048M", SSH: true}); err != nil {
		t.Fatal(err)
	}
	call := f.Call("build")
	_, rest, _ := strings.Cut(call, "--file ")
	path, _, _ := strings.Cut(rest, " ")
	if b, err := os.ReadFile(path); err != nil || string(b) != "FROM alpine\n" || !strings.Contains(call, "--memory 2048M") || !strings.Contains(call, "--ssh default") {
		t.Fatalf("build = %q, %v", call, err)
	}
}

func TestRestartWaitsUntilTheContainerHasStopped(t *testing.T) {
	r, f, _ := upFixture(t, twoServices)
	one := func(json string) string { return "[" + json + "]" }
	f.OnSequence("inspect t-web-1", one(running("t-web-1", "web", "t", nil)), one(running("t-web-1", "web", "t", nil)), one(stopped("t-web-1", "web", "t", nil)))
	r.waitStopped(context.Background(), "t-web-1")
	if n := countCalls(f.Calls(), "inspect t-web-1"); n != 3 {
		t.Fatalf("polled %d times, want 3", n)
	}
}
