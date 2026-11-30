package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/lars/talos-controller/internal/cluster"
	"github.com/lars/talos-controller/internal/jobs"
	"github.com/lars/talos-controller/internal/talosctl"
)

// handleKubernetesUpgrade runs `talosctl upgrade-k8s` as a background job.
// The upgrade logic (static pods, kubelets, bootstrap manifests) lives in
// talosctl, so we run the bundled binary instead of reimplementing it.
func (s *Server) handleKubernetesUpgrade(w http.ResponseWriter, r *http.Request) {
	c := s.cl(w)
	if c == nil {
		return
	}

	if s.Talosctl == nil {
		writeError(w, http.StatusServiceUnavailable, errors.New("talosctl is not configured"))

		return
	}

	var body struct {
		Version string `json:"version"`
		DryRun  bool   `json:"dryRun"`
		// Node optionally picks the control plane node (name or IP) talosctl talks to.
		Node string `json:"node"`
	}

	if err := decode(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err)

		return
	}

	ctx, cancel := reqCtx(r, 45*time.Second)
	defer cancel()

	tv, err := s.Talosctl.Version(ctx)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err)

		return
	}

	nodes, err := c.ListNodes(ctx)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)

		return
	}

	node, err := pickControlPlane(nodes, body.Node)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)

		return
	}

	cfgPath, _ := s.settings.TalosconfigPath()
	p := s.settings.Prefs()

	args, err := talosctl.UpgradeK8sArgs(talosctl.Target{
		Talosconfig: cfgPath,
		Context:     p.Context,
		Endpoints:   p.Endpoints,
		Node:        node.IP,
	}, body.Version, body.DryRun)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)

		return
	}

	title := fmt.Sprintf("Kubernetes upgrade → %s", body.Version)
	if body.DryRun {
		title += " (dry run)"
	}

	run := s.Talosctl

	job, err := s.jobs.Start("kubernetes-upgrade", title, true, func(ctx context.Context, log func(string, ...any)) error {
		log("talosctl %s via %s (%s)", tv, node.Name, node.IP)
		log("$ talosctl %s", strings.Join(args, " "))

		return run.Run(ctx, args, log)
	})
	if err != nil {
		code := http.StatusInternalServerError
		if errors.Is(err, jobs.ErrBusy) {
			code = http.StatusConflict
		}

		writeError(w, code, err)

		return
	}

	writeJSON(w, http.StatusAccepted, job)
}

// pickControlPlane returns the requested control plane node (by name or IP),
// or the first reachable one when want is empty.
func pickControlPlane(nodes []cluster.Node, want string) (*cluster.Node, error) {
	for i := range nodes {
		n := &nodes[i]
		if n.Role != cluster.RoleControlPlane || !n.Reachable {
			continue
		}

		if want == "" || n.Name == want || n.IP == want {
			return n, nil
		}
	}

	if want != "" {
		return nil, fmt.Errorf("%q is not a reachable control plane node", want)
	}

	return nil, errors.New("no reachable control plane node")
}
