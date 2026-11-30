package talosctl

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestUpgradeK8sArgs(t *testing.T) {
	tgt := Target{Talosconfig: "/data/talosconfig", Context: "home", Endpoints: []string{"10.0.0.1", "10.0.0.2"}, Node: "10.0.0.1"}

	got, err := UpgradeK8sArgs(tgt, "v1.35.1", true)
	if err != nil {
		t.Fatal(err)
	}

	want := []string{
		"--talosconfig", "/data/talosconfig", "--context", "home", "--endpoints", "10.0.0.1,10.0.0.2",
		"--nodes", "10.0.0.1", "upgrade-k8s", "--to", "1.35.1", "--dry-run",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v\nwant %v", got, want)
	}

	got, err = UpgradeK8sArgs(Target{Talosconfig: "/c", Node: "n"}, "1.35.0-rc.1", false)
	if err != nil {
		t.Fatal(err)
	}

	want = []string{"--talosconfig", "/c", "--nodes", "n", "upgrade-k8s", "--to", "1.35.0-rc.1"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v\nwant %v", got, want)
	}
}

func TestUpgradeK8sArgsRejects(t *testing.T) {
	ok := Target{Talosconfig: "/c", Node: "n"}

	for _, v := range []string{"", "latest", "1.35", "--dry-run", "1.35.1 --force", "v1.35.1;ls"} {
		if _, err := UpgradeK8sArgs(ok, v, false); err == nil {
			t.Errorf("version %q accepted", v)
		}
	}

	if _, err := UpgradeK8sArgs(Target{Node: "n"}, "1.35.1", false); err == nil {
		t.Error("missing talosconfig accepted")
	}

	if _, err := UpgradeK8sArgs(Target{Talosconfig: "/c"}, "1.35.1", false); err == nil {
		t.Error("missing node accepted")
	}
}

func TestParseVersion(t *testing.T) {
	cases := map[string]string{
		"Client:\n\tTag:         v1.14.5\n": "v1.14.5",
		"Client v1.15.0-alpha.1\n":          "v1.15.0-alpha.1",
		"garbage":                           "",
	}
	for in, want := range cases {
		if got := parseVersion(in); got != want {
			t.Errorf("parseVersion(%q) = %q, want %q", in, got, want)
		}
	}
}

// fakeTalosctl writes a shell script standing in for talosctl.
func fakeTalosctl(t *testing.T, body string) string {
	t.Helper()

	p := filepath.Join(t.TempDir(), "talosctl")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	return p
}

func TestRunStreamsOutput(t *testing.T) {
	r := New(fakeTalosctl(t, `echo "args: $*"; echo "to stderr" >&2; echo; echo done`))

	var lines []string

	err := r.Run(context.Background(), []string{"a", "b"}, func(f string, a ...any) {
		lines = append(lines, a[0].(string))
	})
	if err != nil {
		t.Fatal(err)
	}

	if got := strings.Join(lines, "|"); got != "args: a b|to stderr|done" {
		t.Errorf("lines = %q", got)
	}
}

func TestRunFailure(t *testing.T) {
	r := New(fakeTalosctl(t, `echo boom; exit 3`))

	err := r.Run(context.Background(), nil, func(string, ...any) {})
	if err == nil || !strings.Contains(err.Error(), "exit status 3") {
		t.Errorf("err = %v", err)
	}
}

func TestRunCancel(t *testing.T) {
	r := New(fakeTalosctl(t, `exec sleep 30`))

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	start := time.Now()

	err := r.Run(ctx, nil, func(string, ...any) {})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v", err)
	}

	if time.Since(start) > 5*time.Second {
		t.Error("process was not killed on cancel")
	}
}

func TestVersion(t *testing.T) {
	r := New(fakeTalosctl(t, `echo "Client:"; echo "	Tag:         v1.14.5"`))

	v, err := r.Version(context.Background())
	if err != nil || v != "v1.14.5" {
		t.Errorf("Version() = %q, %v", v, err)
	}

	if _, err := New(filepath.Join(t.TempDir(), "missing")).Version(context.Background()); err == nil {
		t.Error("missing binary reported as usable")
	}
}
