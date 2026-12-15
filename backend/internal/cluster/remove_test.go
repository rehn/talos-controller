package cluster

import (
	"strings"
	"testing"
)

func members(healthy ...bool) *EtcdInfo {
	info := &EtcdInfo{}
	for i, h := range healthy {
		name := []string{"cp1", "cp2", "cp3", "cp4", "cp5"}[i]
		info.Members = append(info.Members, EtcdMember{Hostname: name, NodeIP: "10.0.0." + string(rune('1'+i)), Healthy: h})
	}

	return info
}

func cp(name, ip string) Node {
	return Node{Name: name, IP: ip, Role: RoleControlPlane, Ready: true, Reachable: true, InKubernetes: true}
}

func worker(name, ip string) Node {
	return Node{Name: name, IP: ip, Role: RoleWorker, Ready: true, Reachable: true, InKubernetes: true}
}

func contains(list []string, sub string) bool {
	for _, s := range list {
		if strings.Contains(s, sub) {
			return true
		}
	}

	return false
}

func TestCheckRemovalWorker(t *testing.T) {
	w1, w2 := worker("w1", "10.0.1.1"), worker("w2", "10.0.1.2")
	chk := checkRemoval(removalFacts{target: w1, nodes: []Node{cp("cp1", "10.0.0.1"), w1, w2}, talosEndpoints: []string{"10.0.0.1"}})

	if len(chk.Blockers) != 0 || len(chk.Warnings) != 0 {
		t.Fatalf("got %+v", chk)
	}

	chk = checkRemoval(removalFacts{target: w1, nodes: []Node{cp("cp1", "10.0.0.1"), w1}, talosEndpoints: []string{"10.0.0.1"}})
	if !contains(chk.Warnings, "last worker") {
		t.Fatalf("want last-worker warning, got %+v", chk)
	}
}

func TestCheckRemovalUnreachable(t *testing.T) {
	w := worker("w1", "10.0.1.1")
	w.Reachable = false

	chk := checkRemoval(removalFacts{target: w})
	if len(chk.Blockers) != 0 || !chk.Forget || !contains(chk.Warnings, "only removed from Kubernetes.") {
		t.Fatalf("got %+v", chk)
	}

	// A dead control plane is still subject to the etcd rules.
	cp1, cp2 := cp("cp1", "10.0.0.1"), cp("cp2", "10.0.0.2")
	cp1.Reachable = false

	chk = checkRemoval(removalFacts{target: cp1, nodes: []Node{cp1, cp2}, etcd: members(false, true), talosEndpoints: []string{"10.0.0.2"}})
	if len(chk.Blockers) != 0 || !chk.Forget || !contains(chk.Warnings, "Kubernetes and etcd") {
		t.Fatalf("control plane: got %+v", chk)
	}

	chk = checkRemoval(removalFacts{target: cp1, nodes: []Node{cp1}, etcd: members(false), talosEndpoints: []string{"10.0.0.2"}})
	if !contains(chk.Blockers, "last etcd member") {
		t.Fatalf("last member: got %+v", chk)
	}
}

func TestCheckRemovalControlPlaneQuorum(t *testing.T) {
	cp1, cp2, cp3 := cp("cp1", "10.0.0.1"), cp("cp2", "10.0.0.2"), cp("cp3", "10.0.0.3")
	nodes := []Node{cp1, cp2, cp3}
	eps := []string{"10.0.0.2"}

	chk := checkRemoval(removalFacts{target: cp1, nodes: nodes, etcd: members(true, true, true), talosEndpoints: eps})
	if len(chk.Blockers) != 0 || !contains(chk.Warnings, "tolerates 0 instead of 1") {
		t.Fatalf("3→2: got %+v", chk)
	}

	chk = checkRemoval(removalFacts{target: cp1, nodes: nodes, etcd: members(true, false, true), talosEndpoints: eps})
	if !contains(chk.Blockers, "cp2 is unhealthy") {
		t.Fatalf("unhealthy peer: got %+v", chk)
	}

	// The unhealthy member is the one being removed, which is fine.
	chk = checkRemoval(removalFacts{target: cp1, nodes: nodes, etcd: members(false, true, true), talosEndpoints: eps})
	if len(chk.Blockers) != 0 {
		t.Fatalf("unhealthy target: got %+v", chk)
	}

	chk = checkRemoval(removalFacts{target: cp1, nodes: []Node{cp1}, etcd: members(true), talosEndpoints: eps})
	if !contains(chk.Blockers, "last etcd member") {
		t.Fatalf("last member: got %+v", chk)
	}

	chk = checkRemoval(removalFacts{target: cp1, nodes: nodes, etcd: &EtcdInfo{Error: "boom"}, talosEndpoints: eps})
	if !contains(chk.Blockers, "cannot read etcd members: boom") {
		t.Fatalf("no etcd: got %+v", chk)
	}
}

func TestCheckRemovalEndpoints(t *testing.T) {
	cp1, cp2, cp3 := cp("cp1", "10.0.0.1"), cp("cp2", "10.0.0.2"), cp("cp3", "10.0.0.3")
	f := removalFacts{target: cp1, nodes: []Node{cp1, cp2, cp3}, etcd: members(true, true, true)}

	f.talosEndpoints = []string{"10.0.0.1"}
	if chk := checkRemoval(f); !contains(chk.Blockers, "only Talos endpoint") {
		t.Fatalf("only endpoint: got %+v", chk)
	}

	f.talosEndpoints = []string{"https://10.0.0.1:50000", "10.0.0.2"}
	if chk := checkRemoval(f); len(chk.Blockers) != 0 || !contains(chk.Warnings, "one of the app's Talos endpoints") {
		t.Fatalf("one of endpoints: got %+v", chk)
	}

	f.talosEndpoints = []string{"10.0.0.2"}
	f.clusterEndpoint = "https://10.0.0.1:6443"

	if chk := checkRemoval(f); !contains(chk.Blockers, "Kubernetes API endpoint") {
		t.Fatalf("cluster endpoint: got %+v", chk)
	}

	f.clusterEndpoint = "https://10.0.0.100:6443"
	if chk := checkRemoval(f); len(chk.Blockers) != 0 {
		t.Fatalf("VIP endpoint: got %+v", chk)
	}
}
