// Package talosctl runs the bundled talosctl binary for operations that are
// only implemented there, such as Kubernetes upgrades.
package talosctl

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Runner executes talosctl.
type Runner struct {
	path string

	once    sync.Once
	version string
	err     error
}

// New creates a runner for the binary at path ("" = "talosctl" from PATH).
func New(path string) *Runner {
	if path == "" {
		path = "talosctl"
	}

	return &Runner{path: path}
}

// Version returns the client version of the binary, or why it is unusable.
// The result is cached: the binary does not change while the app runs.
func (r *Runner) Version(ctx context.Context) (string, error) {
	r.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()

		out, err := exec.CommandContext(ctx, r.path, "version", "--client", "--short").CombinedOutput()
		if err != nil {
			r.err = fmt.Errorf("talosctl not usable (%s): %w", r.path, err)

			return
		}

		r.version = parseVersion(string(out))
		if r.version == "" {
			r.err = fmt.Errorf("could not parse talosctl version from %q", strings.TrimSpace(string(out)))
		}
	})

	return r.version, r.err
}

var versionRe = regexp.MustCompile(`v\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?`)

func parseVersion(out string) string {
	return versionRe.FindString(out)
}

// Target is the cluster talosctl talks to.
type Target struct {
	Talosconfig string
	Context     string
	Endpoints   []string
	Node        string
}

func (t Target) args() []string {
	args := []string{"--talosconfig", t.Talosconfig}

	if t.Context != "" {
		args = append(args, "--context", t.Context)
	}

	if len(t.Endpoints) > 0 {
		args = append(args, "--endpoints", strings.Join(t.Endpoints, ","))
	}

	return append(args, "--nodes", t.Node)
}

var k8sVersionRe = regexp.MustCompile(`^v?\d+\.\d+\.\d+(-[0-9A-Za-z.]+)?$`)

// UpgradeK8sArgs builds the arguments for `talosctl upgrade-k8s`.
func UpgradeK8sArgs(t Target, version string, dryRun bool) ([]string, error) {
	if t.Talosconfig == "" {
		return nil, errors.New("no talosconfig file")
	}

	if t.Node == "" {
		return nil, errors.New("no control plane node")
	}

	// Strict check so a version can never be read as an extra flag.
	if !k8sVersionRe.MatchString(version) {
		return nil, fmt.Errorf("invalid Kubernetes version %q", version)
	}

	args := append(t.args(), "upgrade-k8s", "--to", strings.TrimPrefix(version, "v"))
	if dryRun {
		args = append(args, "--dry-run")
	}

	return args, nil
}

// Run executes talosctl with args and sends each output line to log.
// Cancelling ctx kills the process.
func (r *Runner) Run(ctx context.Context, args []string, log func(string, ...any)) error {
	cmd := exec.CommandContext(ctx, r.path, args...)
	// Don't hang on cancel if a child process keeps the output pipe open.
	cmd.WaitDelay = 10 * time.Second

	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw

	if err := cmd.Start(); err != nil {
		_ = pw.Close()

		return fmt.Errorf("starting talosctl: %w", err)
	}

	done := make(chan struct{})

	go func() {
		defer close(done)

		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 64*1024), 1024*1024)

		for sc.Scan() {
			if line := strings.TrimRight(sc.Text(), " \r"); line != "" {
				log("%s", line)
			}
		}

		// Keep draining so talosctl never blocks on a full pipe.
		_, _ = io.Copy(io.Discard, pr)
	}()

	err := cmd.Wait()
	_ = pw.Close()
	<-done

	if ctx.Err() != nil {
		return ctx.Err()
	}

	if err != nil {
		return fmt.Errorf("talosctl failed: %w", err)
	}

	return nil
}
