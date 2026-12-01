package cluster

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// UpgradeOptions controls a rolling Talos upgrade.
type UpgradeOptions struct {
	Stage           bool `json:"stage"`
	Force           bool `json:"force"`
	SkipPreflight   bool `json:"skipPreflight"`
	ContinueOnError bool `json:"continueOnError"`
}

// Logger receives progress lines.
type Logger func(format string, args ...any)

// ImageTag returns the tag part of an image reference ("" for digests / no tag).
func ImageTag(image string) string {
	if strings.Contains(image, "@") {
		return ""
	}

	slash := strings.LastIndex(image, "/")
	colon := strings.LastIndex(image, ":")

	if colon > slash {
		return image[colon+1:]
	}

	return ""
}

// ReplaceTag swaps the tag on an image reference.
func ReplaceTag(image, tag string) string {
	return imageRepo(image) + ":" + tag
}

// imageRepo strips the tag and digest from an image reference.
func imageRepo(image string) string {
	if i := strings.Index(image, "@"); i >= 0 {
		image = image[:i]
	}

	slash := strings.LastIndex(image, "/")
	colon := strings.LastIndex(image, ":")

	if colon > slash {
		image = image[:colon]
	}

	return image
}

// DefaultImageFactory is the public Image Factory registry.
const DefaultImageFactory = "factory.talos.dev"

// SchematicInfo identifies the Image Factory schematic a node booted from.
type SchematicInfo struct {
	ID      string `json:"id"`
	Factory string `json:"factory"`
}

var factoryInstallerRe = regexp.MustCompile(`^([^/]+)/([a-z0-9-]*installer)/[0-9a-f]{64}$`)

// InstallerRepo returns the installer image, without tag, to upgrade a node with.
//
// For nodes booted from Image Factory the schematic the node actually runs wins
// over the configured install image: the machine config is often left at the
// generic ghcr.io/siderolabs/installer (no longer published since Talos 1.14),
// which would also drop overlays such as the Raspberry Pi firmware and any
// extensions. The configured factory host and installer kind are kept when the
// config already points at a factory installer.
func InstallerRepo(current string, s *SchematicInfo) string {
	repo := ""
	if current != "" {
		repo = imageRepo(current)
	}

	if s == nil || s.ID == "" {
		return repo
	}

	if m := factoryInstallerRe.FindStringSubmatch(repo); m != nil {
		return m[1] + "/" + m[2] + "/" + s.ID
	}

	factory := s.Factory
	if factory == "" {
		factory = DefaultImageFactory
	}

	return factory + "/metal-installer/" + s.ID
}

// UpgradeStep is one node in a rolling upgrade plan.
type UpgradeStep struct {
	Node  Node
	Image string
}

// RollingUpgrade upgrades the given nodes one at a time, waiting for each to
// come back healthy before continuing.
func (c *Cluster) RollingUpgrade(ctx context.Context, plan []UpgradeStep, opts UpgradeOptions, log Logger) error {
	failed := 0

	for i, step := range plan {
		if err := ctx.Err(); err != nil {
			return err
		}

		n := step.Node

		log("━━ [%d/%d] %s (%s, %s) → %s", i+1, len(plan), n.Name, n.IP, n.Role, step.Image)

		if step.Image == "" {
			return errors.New("no image for " + n.Name)
		}

		err := c.upgradeOne(ctx, n, step.Image, opts, ImageTag(step.Image), log)
		if err != nil {
			failed++

			log("✗ %s: %v", n.Name, err)

			if ctx.Err() == nil {
				c.logDiagnostics(ctx, n, log)
			}

			if !opts.ContinueOnError {
				return fmt.Errorf("upgrade of %s failed, stopping rollout: %w", n.Name, err)
			}

			continue
		}

		log("✓ %s upgraded", n.Name)
	}

	if failed > 0 {
		return fmt.Errorf("%d node(s) failed to upgrade", failed)
	}

	return nil
}

func (c *Cluster) upgradeOne(ctx context.Context, n Node, image string, opts UpgradeOptions, target string, log Logger) error {
	current, err := c.TalosVersion(ctx, n.IP)
	if err != nil {
		return fmt.Errorf("node unreachable before upgrade: %w", err)
	}

	if target != "" && current == target && !opts.Force {
		log("already on %s, skipping", target)

		return nil
	}

	if !opts.SkipPreflight {
		log("preflight: checking cluster health")

		if err := c.preflight(ctx, n); err != nil {
			return fmt.Errorf("preflight failed (enable 'skip preflight' to override): %w", err)
		}

		log("preflight OK")
	}

	boot0, err := c.BootTime(ctx, n.IP)
	if err != nil {
		return fmt.Errorf("reading boot time: %w", err)
	}

	log("current version %s, upgrading to %s", current, image)
	log("node is pulling the installer image, this can take a few minutes")

	ack, err := c.upgradeRaw(ctx, n.IP, image, opts.Stage, opts.Force)
	if err != nil {
		return fmt.Errorf("upgrade API call (installer image %s): %w", image, err)
	}

	log("upgrade accepted: %s", ack)
	log("waiting for the node to reboot (this can take several minutes)")

	// Talos returns to "running" on the old boot when the upgrade sequence
	// fails before rebooting (e.g. the installer could not write the disk);
	// catching that avoids waiting out the full timeout.
	var (
		sawUpgrading bool
		seqErr       error
	)

	if err := waitFor(ctx, 30*time.Minute, 10*time.Second, func() (bool, string) {
		bt, err := c.BootTime(ctx, n.IP)
		if err != nil {
			return false, "node offline (" + shortErr(err) + ")"
		}

		if bt > boot0+30 {
			return true, ""
		}

		stage, _, err := c.MachineStage(ctx, n.IP)
		if err != nil {
			return false, "still running the old boot"
		}

		if stage == "upgrading" {
			sawUpgrading = true
		}

		if sawUpgrading && stage == "running" {
			seqErr = errors.New("upgrade sequence ended without a reboot, the node is still on the old version (see the kernel log below)")

			return true, ""
		}

		return false, "still running the old boot, machine stage: " + stage
	}, log); err != nil {
		return fmt.Errorf("waiting for reboot: %w", err)
	}

	if seqErr != nil {
		return seqErr
	}

	log("node rebooted, verifying version")

	var running string

	if err := waitFor(ctx, 5*time.Minute, 5*time.Second, func() (bool, string) {
		v, err := c.TalosVersion(ctx, n.IP)
		if err != nil {
			return false, "Talos API not ready (" + shortErr(err) + ")"
		}

		running = v

		return true, ""
	}, log); err != nil {
		return err
	}

	if target != "" && running != target {
		return fmt.Errorf("node came back on %s, expected %s (upgrade may have rolled back)", running, target)
	}

	log("running %s", running)

	if err := c.WaitHealthy(ctx, n, log); err != nil {
		return err
	}

	log("letting the node settle for 30s")

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(30 * time.Second):
	}

	return nil
}

// logDiagnostics writes what the node reports about itself to the job log, so
// a failed upgrade can be understood without talosctl access.
func (c *Cluster) logDiagnostics(ctx context.Context, n Node, log Logger) {
	log("diagnostics for %s:", n.Name)

	v, err := c.TalosVersion(ctx, n.IP)
	if err != nil {
		log("  Talos API unreachable: %s", shortErr(err))

		return
	}

	log("  running version: %s", v)

	if stage, unmet, err := c.MachineStage(ctx, n.IP); err == nil {
		log("  machine stage: %s", stage)

		for _, u := range unmet {
			log("  unmet condition: %s", u)
		}
	}

	if svcs, err := c.Services(ctx, n.IP); err == nil {
		for _, s := range svcs {
			if s.State != "Running" && s.State != "Finished" || s.HealthKnown && !s.Healthy {
				log("  service %s: %s %s %s", s.ID, s.State, s.Message, s.LastEvent)
			}
		}
	}

	out, err := c.Dmesg(ctx, n.IP, 5000)
	if err != nil {
		log("  kernel log unavailable: %s", shortErr(err))

		return
	}

	// machined writes its own log, including the upgrade sequence, to the
	// kernel log with a "[talos]" prefix; driver noise is left out.
	var talos []string

	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "[talos]") {
			talos = append(talos, l)
		}
	}

	if len(talos) > diagLogLines {
		talos = talos[len(talos)-diagLogLines:]
	}

	log("  last %d Talos lines from the kernel log:", len(talos))

	for _, l := range talos {
		log("    %s", l)
	}
}

const diagLogLines = 40

func (c *Cluster) preflight(ctx context.Context, target Node) error {
	nodes, err := c.kubeNodes(ctx)
	if err == nil {
		var notReady []string

		for _, n := range nodes {
			if !n.Ready {
				notReady = append(notReady, n.Name)
			}
		}

		if len(notReady) > 0 {
			return fmt.Errorf("nodes not Ready: %s", strings.Join(notReady, ", "))
		}
	}

	if target.Role == RoleControlPlane {
		var cps []Node

		for _, n := range nodes {
			if n.Role == RoleControlPlane {
				cps = append(cps, n)
			}
		}

		if len(cps) == 0 {
			cps = []Node{target}
		}

		info := c.Etcd(ctx, cps)

		if len(info.Members) == 0 {
			return fmt.Errorf("cannot read etcd members: %s", info.Error)
		}

		for _, m := range info.Members {
			if !m.Healthy {
				return fmt.Errorf("etcd member %s unhealthy", m.Hostname)
			}
		}

		if len(info.Alarms) > 0 {
			return fmt.Errorf("etcd alarms active: %s", strings.Join(info.Alarms, ", "))
		}
	}

	return nil
}

func (c *Cluster) kubeNodeReady(ctx context.Context, name string) (bool, error) {
	nodes, err := c.kubeNodes(ctx)
	if err != nil {
		return false, err
	}

	for _, n := range nodes {
		if n.Name == name {
			return n.Ready, nil
		}
	}

	return false, fmt.Errorf("node %s not registered", name)
}

func waitFor(ctx context.Context, timeout, interval time.Duration, cond func() (bool, string), log Logger) error {
	deadline := time.Now().Add(timeout)
	lastMsg := ""

	for {
		ok, msg := cond()
		if ok {
			return nil
		}

		if msg != lastMsg {
			log("  … %s", msg)
			lastMsg = msg
		}

		if time.Now().After(deadline) {
			return fmt.Errorf("timed out after %s (%s)", timeout, msg)
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
	}
}

// WaitHealthy waits until the node is Ready in Kubernetes and, for control
// planes, its etcd member reports no errors.
func (c *Cluster) WaitHealthy(ctx context.Context, n Node, log Logger) error {
	if n.InKubernetes {
		log("waiting for Kubernetes node Ready")

		if err := waitFor(ctx, 10*time.Minute, 10*time.Second, func() (bool, string) {
			ready, err := c.kubeNodeReady(ctx, n.Name)
			if err != nil {
				return false, err.Error()
			}

			return ready, "NotReady"
		}, log); err != nil {
			return fmt.Errorf("waiting for node Ready: %w", err)
		}
	}

	if n.Role == RoleControlPlane {
		log("waiting for etcd member to be healthy")

		if err := waitFor(ctx, 5*time.Minute, 10*time.Second, func() (bool, string) {
			cctx, cancel := nodeCtx(ctx, n.IP, 6*time.Second)
			defer cancel()

			st, err := c.talos.EtcdStatus(cctx)
			if err != nil || len(st.Messages) == 0 || st.Messages[0].MemberStatus == nil {
				return false, "etcd not responding"
			}

			if errs := st.Messages[0].MemberStatus.Errors; len(errs) > 0 {
				return false, strings.Join(errs, "; ")
			}

			return true, ""
		}, log); err != nil {
			return fmt.Errorf("waiting for etcd: %w", err)
		}
	}

	return nil
}
