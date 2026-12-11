// Package alerts watches the cluster in the background and notifies (ntfy,
// email) when something stays wrong for a while, and again when it recovers.
package alerts

import (
	"fmt"
	"strings"

	"github.com/lars/talos-controller/internal/cluster"
)

// Severity values.
const (
	SeverityFail = "fail"
	SeverityWarn = "warn"
)

// Finding is one problem seen in a single evaluation. Key identifies the
// problem across evaluations, so it must not contain changing details.
type Finding struct {
	Key      string `json:"key"`
	Severity string `json:"severity"`
	Title    string `json:"title"`
	Detail   string `json:"detail,omitempty"`
	Node     string `json:"node,omitempty"`
}

// Key prefixes whose findings depend on the Kubernetes API.
var kubePrefixes = []string{"node-notready:", "workload:"}

// findings turns the dashboard overview into per-item findings. unknown
// reports keys whose state could not be determined this time; they are neither
// fired nor resolved.
func findings(ov *cluster.Overview) (out []Finding, unknown func(key string) bool) {
	down := map[string]bool{}
	kubeKnown := false

	for _, n := range ov.Nodes {
		if n.InKubernetes {
			kubeKnown = true
		}

		switch {
		case !n.Reachable:
			down[n.Name] = true
			out = append(out, Finding{
				Key: "node-down:" + n.Name, Severity: SeverityFail, Node: n.Name,
				Title:  fmt.Sprintf("Node %s is unreachable", n.Name),
				Detail: strings.TrimSpace(n.IP + ": " + n.Error),
			})
		case n.InKubernetes && !n.Ready:
			out = append(out, Finding{
				Key: "node-notready:" + n.Name, Severity: SeverityFail, Node: n.Name,
				Title: fmt.Sprintf("Node %s is NotReady", n.Name),
			})
		}
	}

	if !kubeKnown && len(ov.Nodes) > 0 {
		out = append(out, Finding{Key: "kubernetes-api", Severity: SeverityFail, Title: "Kubernetes API is unavailable"})
	}

	out = append(out, etcdFindings(ov.Etcd, down)...)

	for _, ch := range ov.Checks {
		switch ch.ID {
		case "services":
			out = append(out, itemFindings(ch, "service:", "Talos service", always(SeverityFail), down)...)
		case "disk":
			out = append(out, itemFindings(ch, "disk:", "Disk filling up", diskSeverity, down)...)
		case "memory":
			out = append(out, itemFindings(ch, "memory:", "Low memory", always(SeverityWarn), down)...)
		case "workloads":
			out = append(out, itemFindings(ch, "workload:", "Workload", workloadSeverity, nil)...)
		}
	}

	unknown = func(key string) bool {
		if kubeKnown {
			return false
		}

		for _, p := range kubePrefixes {
			if strings.HasPrefix(key, p) {
				return true
			}
		}

		return false
	}

	return out, unknown
}

func etcdFindings(info cluster.EtcdInfo, down map[string]bool) []Finding {
	if len(info.Members) == 0 {
		return []Finding{{Key: "etcd-unreadable", Severity: SeverityFail, Title: "etcd members cannot be read", Detail: info.Error}}
	}

	var out []Finding

	healthy := 0

	for _, m := range info.Members {
		if m.Healthy {
			healthy++

			continue
		}

		// A member on a node that is down is already covered by node-down.
		if down[m.Hostname] {
			continue
		}

		detail := m.Error
		if detail == "" {
			detail = strings.Join(m.Errors, "; ")
		}

		out = append(out, Finding{
			Key: "etcd-member:" + m.Hostname, Severity: SeverityFail, Node: m.Hostname,
			Title: fmt.Sprintf("etcd member %s is unhealthy", m.Hostname), Detail: detail,
		})
	}

	if healthy < len(info.Members)/2+1 {
		out = append(out, Finding{
			Key: "etcd-quorum", Severity: SeverityFail, Title: "etcd has lost quorum",
			Detail: fmt.Sprintf("%d of %d members healthy", healthy, len(info.Members)),
		})
	}

	for _, a := range info.Alarms {
		out = append(out, Finding{Key: "etcd-alarm:" + a, Severity: SeverityFail, Title: "etcd alarm", Detail: a})
	}

	return out
}

// itemFindings makes one finding per check item. Items look like
// "<subject>: <details>"; the subject is stable, the details are not.
func itemFindings(ch cluster.Check, prefix, what string, severity func(item string) string, down map[string]bool) []Finding {
	var out []Finding

	for _, item := range ch.Items {
		subject, _, _ := strings.Cut(item, ": ")

		// Subjects start with the node name ("w2/kubelet", "w2 /var"), except
		// workload subjects ("pod ns/name").
		node := ""
		if down != nil {
			node, _, _ = strings.Cut(subject, "/")
			node, _, _ = strings.Cut(node, " ")

			if down[node] {
				continue
			}
		}

		out = append(out, Finding{
			Key: prefix + subject, Severity: severity(item), Node: node,
			Title: what + ": " + subject, Detail: item,
		})
	}

	return out
}

func always(sev string) func(string) string { return func(string) string { return sev } }

// diskSeverity matches checkDisk: items read "<node> <mount>: <pct>% used".
func diskSeverity(item string) string {
	var pct float64

	_, rest, _ := strings.Cut(item, ": ")
	if _, err := fmt.Sscanf(rest, "%f%%", &pct); err == nil && pct >= 95 {
		return SeverityFail
	}

	return SeverityWarn
}

// workloadSeverity matches checkWorkloads: only kube-system pods are failures.
func workloadSeverity(item string) string {
	if strings.HasPrefix(item, "pod kube-system/") {
		return SeverityFail
	}

	return SeverityWarn
}
