package cluster

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cosi-project/runtime/pkg/safe"
	machineapi "github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/resources/config"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// RemovalCheck says whether a node can be removed and what to be aware of.
type RemovalCheck struct {
	Node     Node     `json:"node"`
	Blockers []string `json:"blockers"`
	Warnings []string `json:"warnings"`
	// Forget means the node can't be reset, so removal only takes it out of
	// Kubernetes and etcd and leaves the machine untouched.
	Forget bool `json:"forget"`
}

// removalFacts is everything checkRemoval needs, gathered up front so the
// rules can be tested without a cluster.
type removalFacts struct {
	target          Node
	nodes           []Node
	etcd            *EtcdInfo
	talosEndpoints  []string
	clusterEndpoint string
}

func checkRemoval(f removalFacts) RemovalCheck {
	t := f.target
	chk := RemovalCheck{Node: t, Blockers: []string{}, Warnings: []string{}}
	isTarget := func(host string) bool { return host != "" && (host == t.IP || host == t.Name) }

	if !t.Reachable {
		chk.Forget = true

		from := "Kubernetes"
		if t.Role == RoleControlPlane {
			from = "Kubernetes and etcd"
		}

		chk.Warnings = append(chk.Warnings, "the node does not answer the Talos API, so it can't be drained or wiped; it is only removed from "+from+
			". Keep the machine off or wipe it before it boots again, otherwise it rejoins the cluster")
	}

	var notReady []string

	others := 0

	for _, n := range f.nodes {
		if n.Name == t.Name {
			continue
		}

		if !n.Ready {
			notReady = append(notReady, n.Name)
		}

		if n.Role == t.Role {
			others++
		}
	}

	if len(notReady) > 0 {
		chk.Warnings = append(chk.Warnings, "other nodes are not Ready ("+strings.Join(notReady, ", ")+"); drained pods may have nowhere to go")
	}

	if t.Role == RoleWorker && len(f.nodes) > 0 && others == 0 {
		chk.Warnings = append(chk.Warnings, "this is the last worker; workloads will only run on control planes that allow scheduling")
	}

	if t.Role == RoleControlPlane {
		chk.Blockers = append(chk.Blockers, etcdBlockers(f.etcd, isTarget)...)
		chk.Warnings = append(chk.Warnings, etcdWarnings(f.etcd, isTarget)...)

		if isTarget(hostOf(f.clusterEndpoint)) {
			chk.Blockers = append(chk.Blockers, fmt.Sprintf("the Kubernetes API endpoint (%s) points at this node; move it to a VIP or another control plane first", f.clusterEndpoint))
		}
	}

	var hits int

	for _, ep := range f.talosEndpoints {
		if isTarget(hostOf(ep)) {
			hits++
		}
	}

	switch {
	case hits > 0 && hits == len(f.talosEndpoints):
		chk.Blockers = append(chk.Blockers, "this node is the app's only Talos endpoint; add another control plane as endpoint in Settings first")
	case hits > 0:
		chk.Warnings = append(chk.Warnings, "this node is one of the app's Talos endpoints; remove it in Settings afterwards")
	}

	return chk
}

func remainingMembers(info *EtcdInfo, isTarget func(string) bool) []EtcdMember {
	var out []EtcdMember

	for _, m := range info.Members {
		if !isTarget(m.Hostname) && !isTarget(m.NodeIP) {
			out = append(out, m)
		}
	}

	return out
}

func etcdBlockers(info *EtcdInfo, isTarget func(string) bool) []string {
	if info == nil || len(info.Members) == 0 {
		msg := "cannot read etcd members"
		if info != nil && info.Error != "" {
			msg += ": " + info.Error
		}

		return []string{msg}
	}

	var out []string

	rest := remainingMembers(info, isTarget)
	if len(rest) == 0 {
		out = append(out, "this is the last etcd member; removing it destroys the cluster")
	}

	for _, m := range rest {
		if !m.Healthy {
			out = append(out, fmt.Sprintf("etcd member %s is unhealthy; removing another member could lose quorum", m.Hostname))
		}
	}

	if len(info.Alarms) > 0 {
		out = append(out, "etcd alarms active: "+strings.Join(info.Alarms, ", "))
	}

	return out
}

func etcdWarnings(info *EtcdInfo, isTarget func(string) bool) []string {
	if info == nil || len(info.Members) == 0 {
		return nil
	}

	rest := remainingMembers(info, isTarget)
	if len(rest) == 0 || len(rest) == len(info.Members) {
		return nil
	}

	before, after := (len(info.Members)-1)/2, (len(rest)-1)/2
	if after >= before {
		return nil
	}

	msg := fmt.Sprintf("etcd goes from %d to %d members and tolerates %d instead of %d failed control plane(s)", len(info.Members), len(rest), after, before)
	if after == 0 {
		msg += "; losing one more control plane takes the cluster down"
	}

	return []string{msg}
}

// CheckRemoval reports whether the node can be removed. The role comes from the
// node's machine config when Kubernetes doesn't know the node.
func (c *Cluster) CheckRemoval(ctx context.Context, nameOrIP string) (*RemovalCheck, error) {
	target, err := c.FindNode(ctx, nameOrIP)
	if err != nil {
		return nil, err
	}

	f := removalFacts{target: *target, talosEndpoints: c.Endpoints()}

	if target.Reachable {
		cctx, cancel := nodeCtx(ctx, target.IP, 10*time.Second)

		if mc, err := safe.StateGetByID[*config.MachineConfig](cctx, c.talos.COSI, config.ActiveID); err == nil {
			p := mc.Provider()

			if f.target.Role == RoleUnknown {
				// "init" is the legacy type of the first control plane.
				if t := p.Machine().Type().String(); t == "controlplane" || t == "init" {
					f.target.Role = RoleControlPlane
				} else if t == "worker" {
					f.target.Role = RoleWorker
				}
			}

			if k := p.K8sClusterConfig(); k != nil && k.ClusterEndpoint() != nil {
				f.clusterEndpoint = k.ClusterEndpoint().String()
			}
		}

		cancel()
	}

	f.nodes, _ = c.kubeNodes(ctx)

	if f.target.Role == RoleControlPlane {
		cps := []Node{}

		for _, n := range f.nodes {
			if n.Role == RoleControlPlane {
				cps = append(cps, n)
			}
		}

		if len(cps) == 0 {
			cps = []Node{f.target}
		}

		info := c.Etcd(ctx, cps)
		f.etcd = &info
	}

	chk := checkRemoval(f)

	return &chk, nil
}

// RemoveNode resets a node (gracefully: Talos cordons and drains it and, on a
// control plane, leaves etcd), wipes all its disks and deletes its Kubernetes
// Node object. With reboot the machine restarts afterwards, otherwise it powers off.
func (c *Cluster) RemoveNode(ctx context.Context, n Node, reboot bool, log Logger) error {
	var otherCPs []Node

	if n.Role == RoleControlPlane {
		var err error
		if otherCPs, err = c.otherControlPlanes(ctx, n); err != nil {
			return err
		}
	}

	after := "power off"
	if reboot {
		after = "reboot"
	}

	log("resetting %s (%s): graceful, wipe all disks, then %s", n.Name, n.IP, after)

	cctx, cancel := nodeCtx(ctx, n.IP, 30*time.Second)
	err := c.talos.ResetGeneric(cctx, &machineapi.ResetRequest{Graceful: true, Reboot: reboot, Mode: machineapi.ResetRequest_ALL})

	cancel()

	if err != nil {
		return fmt.Errorf("reset: %w", err)
	}

	log("reset accepted; Talos cordons and drains the node")

	if n.Role == RoleControlPlane {
		log("waiting for %s to leave etcd", n.Name)

		if err := waitFor(ctx, 20*time.Minute, 10*time.Second, func() (bool, string) {
			m, err := c.findEtcdMember(ctx, otherCPs, n)
			if err != nil {
				return false, err.Error()
			}

			return m == nil, "still an etcd member"
		}, log); err != nil {
			return fmt.Errorf("waiting for etcd leave: %w", err)
		}

		log("✓ left etcd")
	}

	log("waiting for the node to wipe its disks and go down")

	// A machine that reboots into maintenance mode serves a certificate our
	// talosconfig doesn't trust, so it counts as down here too.
	if err := waitFor(ctx, 20*time.Minute, 10*time.Second, func() (bool, string) {
		_, err := c.BootTime(ctx, n.IP)

		return err != nil, "Talos API still answering"
	}, log); err != nil {
		return fmt.Errorf("waiting for node to go down: %w", err)
	}

	log("✓ node is down")

	return c.forgetNode(ctx, n, log)
}

// ForgetNode removes a node that no longer answers the Talos API: its etcd
// member (control planes) and its Kubernetes Node object. The machine itself
// is untouched.
func (c *Cluster) ForgetNode(ctx context.Context, n Node, log Logger) error {
	if n.Role == RoleControlPlane {
		otherCPs, err := c.otherControlPlanes(ctx, n)
		if err != nil {
			return err
		}

		m, err := c.findEtcdMember(ctx, otherCPs, n)
		if err != nil {
			return fmt.Errorf("reading etcd members: %w", err)
		}

		if m == nil {
			log("%s is not an etcd member", n.Name)
		} else if err := c.removeEtcdMember(ctx, otherCPs, m.Id); err != nil {
			return fmt.Errorf("removing etcd member %x: %w", m.Id, err)
		} else {
			log("✓ removed etcd member %x (%s)", m.Id, n.Name)
		}
	}

	return c.forgetNode(ctx, n, log)
}

func (c *Cluster) forgetNode(ctx context.Context, n Node, log Logger) error {
	if n.InKubernetes {
		kc, err := c.Kube(ctx)
		if err != nil {
			return fmt.Errorf("deleting Kubernetes node: %w", err)
		}

		err = kc.CoreV1().Nodes().Delete(ctx, n.Name, metav1.DeleteOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("deleting Kubernetes node: %w", err)
		}

		log("✓ deleted Kubernetes node %s", n.Name)
	}

	for _, ep := range c.Endpoints() {
		if h := hostOf(ep); h == n.IP || h == n.Name {
			log("note: %s is still listed as a Talos endpoint; remove it in Settings", ep)
		}
	}

	return nil
}

func (c *Cluster) otherControlPlanes(ctx context.Context, n Node) ([]Node, error) {
	nodes, err := c.kubeNodes(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing control planes: %w", err)
	}

	var out []Node

	for _, o := range nodes {
		if o.Role == RoleControlPlane && o.Name != n.Name {
			out = append(out, o)
		}
	}

	if len(out) == 0 {
		return nil, errors.New("no other control plane to reach etcd through")
	}

	return out, nil
}

func (c *Cluster) removeEtcdMember(ctx context.Context, from []Node, id uint64) error {
	var err error

	for _, cp := range from {
		cctx, cancel := nodeCtx(ctx, cp.IP, 15*time.Second)
		err = c.talos.EtcdRemoveMemberByID(cctx, &machineapi.EtcdRemoveMemberByIDRequest{MemberId: id})

		cancel()

		if err == nil {
			return nil
		}
	}

	return err
}

// findEtcdMember returns n's etcd member as seen by the first control plane
// in from that answers, or nil if n isn't a member.
func (c *Cluster) findEtcdMember(ctx context.Context, from []Node, n Node) (*machineapi.EtcdMember, error) {
	var lastErr error

	for _, cp := range from {
		cctx, cancel := nodeCtx(ctx, cp.IP, 6*time.Second)
		resp, err := c.talos.EtcdMemberList(cctx, &machineapi.EtcdMemberListRequest{})

		cancel()

		if err != nil || len(resp.Messages) == 0 {
			if err != nil {
				lastErr = errors.New(shortErr(err))
			}

			continue
		}

		for _, m := range resp.Messages[0].Members {
			if m.Hostname == n.Name {
				return m, nil
			}
		}

		return nil, nil
	}

	if lastErr == nil {
		lastErr = errors.New("no control plane answered")
	}

	return nil, lastErr
}
