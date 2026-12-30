package compose

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const noShell = `failed to find target executable /bin/sh`

func countCalls(calls []string, prefix string) int {
	n := 0
	for _, c := range calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

// The script runs for real here, against directories instead of volumes.
func TestVolumeInitScript(t *testing.T) {
	run := func(t *testing.T, mode string, seed func(image string)) (string, string) {
		t.Helper()
		vol, image := t.TempDir(), filepath.Join(t.TempDir(), "with space")
		if err := os.Mkdir(filepath.Join(vol, "lost+found"), 0o700); err != nil {
			t.Fatal(err)
		}
		if seed != nil {
			seed(image)
		}
		out, err := exec.Command("/bin/sh", "-c", volumeInitScript, "sh", vol, image, mode).Output()
		if err != nil {
			t.Fatalf("script: %v", err)
		}
		if _, err := os.Stat(filepath.Join(vol, "lost+found")); !os.IsNotExist(err) {
			t.Fatal("lost+found must go")
		}
		return vol, string(out)
	}
	seed := func(image string) {
		_ = os.MkdirAll(filepath.Join(image, "sub"), 0o755)
		_ = os.WriteFile(filepath.Join(image, ".hidden"), []byte("h"), 0o600)
		_ = os.WriteFile(filepath.Join(image, "sub", "f"), []byte("x"), 0o644)
		_ = os.Symlink("sub/f", filepath.Join(image, "link"))
	}
	t.Run("copies everything", func(t *testing.T) {
		vol, out := run(t, "copy", seed)
		if !strings.Contains(out, "filled") {
			t.Fatalf("output %q", out)
		}
		for _, f := range []string{".hidden", "sub/f", "link"} {
			if _, err := os.Lstat(filepath.Join(vol, f)); err != nil {
				t.Error(err)
			}
		}
		if dst, _ := os.Readlink(filepath.Join(vol, "link")); dst != "sub/f" {
			t.Errorf("symlink became %q", dst)
		}
	})
	t.Run("nocopy", func(t *testing.T) {
		vol, out := run(t, "nocopy", seed)
		if entries, _ := os.ReadDir(vol); len(entries) != 0 || strings.Contains(out, "filled") {
			t.Fatalf("nocopy must leave the volume empty: %v %q", entries, out)
		}
	})
	t.Run("directory missing from the image", func(t *testing.T) {
		if _, out := run(t, "copy", nil); strings.Contains(out, "filled") || strings.Contains(out, "owner") {
			t.Fatalf("output %q", out)
		}
	})
}

const sharedVolume = `
name: t
services:
  backup:
    image: docker.io/library/alpine:3.20
    volumes: ["data:/backup"]
  web:
    image: docker.io/library/alpine:3.20
    volumes: ["data:/var/www"]
  worker:
    image: docker.io/library/alpine:3.20
    volumes: ["data:/work"]
volumes:
  data: {}
`

func volumeFixture(t *testing.T, yaml string) (*Runner, func() string, func(prefix, out string, code int), func() []string) {
	t.Helper()
	r, f, errBuf := upFixture(t, yaml)
	f.On("volume inspect", "Error: not found", 1)
	return r, errBuf.String, f.On, f.Calls
}

func TestNamedVolumeIsFilledByTheFirstServiceWithFiles(t *testing.T) {
	r, f, _ := upFixture(t, sharedVolume)
	f.On("volume inspect", "Error: not found", 1)
	f.OnSequence("run --rm", "started\n", "started\nfilled\n")
	if err := r.EnsureVolumes(context.Background()); err != nil {
		t.Fatal(err)
	}
	calls := strings.Join(f.Calls(), "\n")
	if !strings.Contains(calls, " /backup copy") || !strings.Contains(calls, " /var/www copy") || strings.Contains(calls, " /work copy") {
		t.Fatalf("services must be tried in turn until one fills the volume:\n%s", calls)
	}
}

func TestNamedVolumeInitFailures(t *testing.T) {
	t.Run("a failed copy leaves no half-filled volume", func(t *testing.T) {
		r, _, on, calls := volumeFixture(t, sharedVolume)
		// The fake reports failures on stderr, so a wrapper prints the
		// marker that shows the script had started.
		on("run --rm", "", 1)
		fakeStdout(t, r, "run --rm", "started", 1)
		err := r.EnsureVolumes(context.Background())
		if err == nil || !strings.Contains(err.Error(), "copying the files") {
			t.Fatalf("expected the copy to fail, got %v", err)
		}
		if countCalls(calls(), "volume delete t_data") != 1 {
			t.Fatalf("the volume must be removed: %v", calls())
		}
	})
	t.Run("an image without a shell only warns", func(t *testing.T) {
		r, warnings, on, calls := volumeFixture(t, sharedVolume)
		on("run --rm", noShell, 1)
		if err := r.EnsureVolumes(context.Background()); err != nil {
			t.Fatal(err)
		}
		if countCalls(calls(), "volume delete") != 0 || !strings.Contains(warnings(), "could not remove lost+found") {
			t.Fatalf("expected a warning and the volume kept:\n%s\n%v", warnings(), calls())
		}
	})
}

// fakeStdout wraps the fake runtime so that calls starting with prefix print
// out on stdout and exit with code.
func fakeStdout(t *testing.T, r *Runner, prefix, out string, code int) {
	t.Helper()
	inner := r.Engine.Bin
	bin := filepath.Join(t.TempDir(), "container")
	script := "#!/bin/sh\n'" + inner + "' \"$@\"; c=$?\ncase \"$*\" in '" + prefix + "'*) echo " + out + "; exit " + string(rune('0'+code)) + ";; esac\nexit $c\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	r.Engine.Bin = bin
}

func TestVolumesOfUnselectedServicesAreLeftForLater(t *testing.T) {
	r, f, _ := upFixture(t, `
name: t
services:
  web:
    image: docker.io/library/alpine:3.20
    volumes: ["web:/w"]
  db:
    image: docker.io/library/alpine:3.20
    volumes: ["db:/d"]
volumes:
  web: {}
  db: {}
  unused: {}
`)
	f.On("volume inspect", "Error: not found", 1)
	p, err := r.Project.WithSelectedServices([]string{"web"})
	if err != nil {
		t.Fatal(err)
	}
	r.Project = p
	if err := r.EnsureVolumes(context.Background()); err != nil {
		t.Fatal(err)
	}
	calls := strings.Join(f.Calls(), "\n")
	if !strings.Contains(calls, "volume=web t_web") || !strings.Contains(calls, "volume=unused t_unused") || strings.Contains(calls, "t_db") {
		t.Fatalf("db's volume must wait for db, whose image fills it:\n%s", calls)
	}
}

const anonymousYAML = `
name: t
services:
  a:
    image: docker.io/library/alpine:3.20
    volumes:
      - /app/node_modules
      - {type: volume, target: /cache, volume: {nocopy: true}}
`

func TestUpFillsAnonymousVolumesInOneGo(t *testing.T) {
	r, f, errBuf := upFixture(t, anonymousYAML, "t-a-1")
	if _, err := r.Up(context.Background(), UpOptions{Detach: true}); err != nil {
		t.Fatalf("up: %v\n%s", err, errBuf)
	}
	calls := f.Calls()
	if countCalls(calls, "volume create --label com.apple.container.resource.anonymous ") != 2 || countCalls(calls, "run --rm") != 1 {
		t.Fatalf("expected two volumes prepared by one helper:\n%s", strings.Join(calls, "\n"))
	}
	joined := strings.Join(calls, "\n")
	if !strings.Contains(joined, "/0 /app/node_modules copy") || !strings.Contains(joined, "/1 /cache nocopy") {
		t.Fatalf("wrong modes:\n%s", joined)
	}
	if run, create := indexOf(calls, "run --rm"), indexOf(calls, "create --name t-a-1"); run < 0 || run > create {
		t.Fatalf("volumes must be filled before the container exists:\n%s", joined)
	}
}

func TestFailedCreateRemovesItsAnonymousVolumes(t *testing.T) {
	r, f, _ := upFixture(t, anonymousYAML, "t-a-1")
	f.On("create --name", "boom", 1)
	if _, err := r.Up(context.Background(), UpOptions{Detach: true}); err == nil {
		t.Fatal("create must fail")
	}
	if n := countCalls(f.Calls(), "volume delete"); n != 2 {
		t.Fatalf("%d volumes removed, want 2: %v", n, f.Calls())
	}
}

func TestRunRmRemovesItsAnonymousVolumes(t *testing.T) {
	for _, remove := range []bool{true, false} {
		r, f, _ := upFixture(t, anonymousYAML, "t-a-run-x")
		if _, err := r.Run(context.Background(), RunOptions{Service: "a", Name: "t-a-run-x", NoTTY: true, Remove: remove}); err != nil {
			t.Fatal(err)
		}
		want := 0
		if remove {
			want = 2
		}
		if n := countCalls(f.Calls(), "volume delete"); n != want {
			t.Fatalf("remove=%v: %d volumes removed, want %d", remove, n, want)
		}
	}
}
