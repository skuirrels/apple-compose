package dockercli

import (
	"slices"
	"strings"
	"testing"
)

func TestBuildPushesEveryTagAfterBuilding(t *testing.T) {
	h := newHarness(t)
	h.fake.Reset()
	if code := h.run("build", "-t", "r.test/app:1", "-t", "r.test/app:2", "-t", "r.test/app:1", "--push", "./app"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.err)
	}
	want := []string{
		"build --tag r.test/app:1 --tag r.test/app:2 --tag r.test/app:1 ./app",
		"image push r.test/app:1",
		"image push r.test/app:2",
	}
	if got := h.fake.Calls(); !slices.Equal(got, want) {
		t.Fatalf("calls = %q, want %q", got, want)
	}
}

func TestBuildPushFailures(t *testing.T) {
	h := newHarness(t)
	h.fake.On("build", "", 3)
	if code := h.run("build", "-t", "r.test/app", "--push", "."); code != 3 || h.fake.Called("image push") {
		t.Fatalf("a failed build must not push: exit %d, %q", code, h.fake.Calls())
	}
	h = newHarness(t)
	h.fake.On("image push", "", 4)
	if code := h.run("build", "-t", "r.test/app", "--push", "."); code != 4 {
		t.Fatalf("a refused push must fail: exit %d", code)
	}
	for _, args := range [][]string{
		{"build", "--push", "."},
		{"build", "--push", "-t", "r.test/app", "-o", "out", "."},
	} {
		h = newHarness(t)
		if code := h.run(args...); code == 0 || h.fake.Called("build") {
			t.Fatalf("%v must be refused before building: exit %d, %q", args, code, h.fake.Calls())
		}
	}
}

func TestIgnoredBuildSwitchesLeaveTheContextAlone(t *testing.T) {
	for _, n := range ignoredBuildSwitches {
		h := newHarness(t)
		if code := h.run("build", "--"+n, "./app"); code != 0 || h.execd() != "build ./app" {
			t.Errorf("--%s: exit %d, ran %q", n, code, h.execd())
		}
	}
}

func TestBuildReportsAreRefusedWithoutBuilding(t *testing.T) {
	for _, flag := range []string{"--check", "--call=check", "--call=outline"} {
		h := newHarness(t)
		if code := h.run("build", flag, "./app"); code == 0 || h.execd() != "" || h.fake.Called("build") {
			t.Errorf("%s: exit %d, ran %q", flag, code, h.execd())
		}
		if !strings.Contains(h.err.String(), flag+" is not supported") {
			t.Errorf("%s: message %q", flag, h.err)
		}
	}
	for _, flag := range []string{"--check=false", "--call=build"} {
		h := newHarness(t)
		if code := h.run("build", flag, "./app"); code != 0 || h.execd() != "build ./app" {
			t.Errorf("%s: exit %d, ran %q", flag, code, h.execd())
		}
	}
}
