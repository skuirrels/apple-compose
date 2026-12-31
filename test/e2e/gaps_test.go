package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// What only the real runtime can confirm of the Docker Compose behaviour the
// unit tests cover against a fake one.
func TestComposeCompatibility(t *testing.T) {
	bin := binary(t)
	const head = `
name: e2egaps
services:
  db:
    build:
      context: .
      dockerfile_inline: |
        FROM alpine:3.20
        HEALTHCHECK --interval=1s --retries=30 CMD test -f /ok
        CMD ["sh", "-c", "sleep 2; touch /ok; exec sleep 600"]
    volumes: ["/anon"]
    post_start: [{command: ["sh", "-c", "echo hooked > /hook"]}]
  web:
    image: alpine:3.20
    command: ["sleep", "600"]
    depends_on: {db: {condition: service_healthy, restart: true}}
  shell:
    image: alpine:3.20
    command: ["cat"]
    stdin_open: true
    tty: true
networks:
  default:
    driver_opts: {com.docker.network.driver.mtu: "%MTU%"}
`
	dir := writeProject(t, strings.ReplaceAll(head, "%MTU%", "1400"))
	c := &cli{t: t, bin: bin, dir: dir}
	t.Cleanup(func() { c.run("down", "-v", "--rmi", "local", "-t", "0") })

	c.must("up", "-d", "--wait")
	if out := c.must("exec", "-T", "db", "cat", "/ok", "/hook"); !strings.Contains(out, "hooked") {
		t.Fatalf("post_start did not run: %q", out)
	}
	if out := c.must("exec", "-T", "web", "cat", "/sys/class/net/eth0/mtu"); !strings.Contains(out, "1400") {
		t.Fatalf("mtu = %q", out)
	}
	if out := c.must("ps", "--format", "{{.Service}}={{.State}}/{{.Health}}"); !strings.Contains(out, "db=running/healthy") || !strings.Contains(out, "shell=running") {
		t.Fatalf("ps:\n%s", out)
	}

	// The anonymous volume outlives the network's replacement.
	c.must("exec", "-T", "db", "sh", "-c", "echo kept > /anon/f")
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(strings.ReplaceAll(head, "%MTU%", "1300")), 0o644); err != nil {
		t.Fatal(err)
	}
	c.must("up", "-d", "--wait", "-t", "0")
	if out := c.must("exec", "-T", "web", "cat", "/sys/class/net/eth0/mtu"); !strings.Contains(out, "1300") {
		t.Fatalf("mtu after the change = %q", out)
	}
	if out := c.must("exec", "-T", "db", "cat", "/anon/f"); !strings.Contains(out, "kept") {
		t.Fatalf("anonymous volume lost: %q", out)
	}
	if out := c.must("restart", "-t", "0", "db"); !strings.Contains(out, "e2egaps-web-1") {
		t.Fatalf("restart must follow restart: true:\n%s", out)
	}
	c.must("scale", "web=2")
	c.must("cp", "compose.yaml", "web:/f")
	c.must("exec", "-T", "--index", "2", "web", "test", "-f", "/f")
	if out := c.must("stats", "--no-stream", "--format", "{{.Name}} {{.PIDs}}"); !strings.Contains(out, "e2egaps-web-2 ") {
		t.Fatalf("stats:\n%s", out)
	}
	c.must("commit", "web", "e2egaps-committed:1")
	t.Cleanup(func() { _ = exec.Command("container", "image", "delete", "e2egaps-committed:1").Run() })
	c.must("export", "-o", filepath.Join(dir, "web.tar"), "web")
	if st, err := os.Stat(filepath.Join(dir, "web.tar")); err != nil || st.Size() < 1<<20 {
		t.Fatalf("export: %v %v", st, err)
	}

	volumes := func() string {
		out, err := exec.Command("container", "volume", "ls", "--quiet").Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	before := strings.Count(volumes(), "\n")
	c.must("down", "-v", "--rmi", "local", "-t", "0")
	if after := strings.Count(volumes(), "\n"); after != before-1 {
		t.Fatalf("down -v must remove the anonymous volume: %d volumes, then %d", before, after)
	}
}
