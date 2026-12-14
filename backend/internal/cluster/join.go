package cluster

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/google/go-containerregistry/pkg/name"
	machineapi "github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/cel"
	"github.com/siderolabs/talos/pkg/machinery/cel/celenv"
	"github.com/siderolabs/talos/pkg/machinery/client"
	coreconfig "github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/container"
	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	"github.com/siderolabs/talos/pkg/machinery/config/types/network"
	"github.com/siderolabs/talos/pkg/machinery/config/types/runtime"
	"github.com/siderolabs/talos/pkg/machinery/config/types/v1alpha1"
	"github.com/siderolabs/talos/pkg/machinery/config/validation"
	cfgres "github.com/siderolabs/talos/pkg/machinery/resources/config"

	"github.com/lars/talos-controller/internal/drift"
)

// JoinRequest describes a machine in maintenance mode to add to the cluster.
type JoinRequest struct {
	IP string `json:"ip"`
	// Template is the existing node whose config is cloned.
	Template string `json:"template"`
	Hostname string `json:"hostname"`
	Disk     string `json:"disk"`
}

// JoinPlan is the config a new node would get, as shown before applying it.
// It never contains secrets.
type JoinPlan struct {
	IP           string `json:"ip"`
	Template     string `json:"template"`
	Hostname     string `json:"hostname"`
	Disk         string `json:"disk"`
	InstallImage string `json:"installImage"`
	ImageReason  string `json:"imageReason"`
	// Config is the full new config with secrets redacted.
	Config string `json:"config"`
	// Changes compares the new config with the template's.
	Changes []ConfigChange `json:"changes"`
	// Removed lists template documents that describe the template's own
	// hardware or network and were left out.
	Removed  []string `json:"removed"`
	Warnings []string `json:"warnings"`
}

// ConfigChange is one setting that differs from the template.
type ConfigChange struct {
	Path   string `json:"path"`
	Before string `json:"before,omitempty"`
	After  string `json:"after,omitempty"`
}

// joinSpec is what changes from the template's config.
type joinSpec struct {
	Hostname string
	Disk     string
	Image    string
}

// Documents tied to the template's own network links and addresses. They
// would point at links the new machine may not have or reuse the template's
// addresses, so they are left out; DHCP (with a reservation) covers the new
// node until they are added again.
var machineSpecificKinds = []string{
	network.HostnameKind,
	network.LinkKind,
	network.LinkAliasKind,
	network.BondKind,
	network.VLANKind,
	network.BridgeKind,
	network.DummyLinkKind,
	network.VethKind,
	network.WireguardKind,
	network.EthernetKind,
	network.DHCPv4Kind,
	network.DHCPv6Kind,
	network.Layer2VIPKind,
	network.HCloudVIPKind,
}

// Volume documents select disks by expression rather than naming the
// template's disks, so they are kept, but they are worth pointing out.
var volumeKinds = []string{
	"UserVolumeConfig", "RawVolumeConfig", "ExistingVolumeConfig", "ExternalVolumeConfig",
	"SwapVolumeConfig", "LVMVolumeGroupConfig", "LVMLogicalVolumeConfig", "RAIDArrayConfig",
}

var hostnameRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// metalMode validates a config the way an installing bare-metal node does.
type metalMode struct{}

func (metalMode) String() string        { return "metal" }
func (metalMode) RequiresInstall() bool { return true }
func (metalMode) InContainer() bool     { return false }

var _ validation.RuntimeMode = metalMode{}

// buildJoinConfig turns the template node's config into one for a new node:
// same cluster secrets and settings, its own hostname, install disk and image,
// and none of the template's machine-specific settings.
func buildJoinConfig(template []byte, spec joinSpec) (cfg coreconfig.Provider, removed []string, err error) {
	tp, err := configloader.NewFromBytes(template)
	if err != nil {
		return nil, nil, fmt.Errorf("reading template config: %w", err)
	}

	raw := tp.RawV1Alpha1()
	if raw == nil || raw.MachineConfig == nil {
		return nil, nil, errors.New("template config has no v1alpha1 machine section")
	}

	// A template with a HostnameConfig document is on Talos 1.12+, where the
	// v1alpha1 hostname is deprecated; follow whichever style it uses.
	hostnameDoc := tp.Has(network.HostnameKind)

	v1 := raw.DeepCopy()
	m := v1.MachineConfig
	m.MachineCertSANs = nil

	// Since Talos 1.14 the install disk and image live in an
	// UnattendedInstallConfig document instead of machine.install.
	var unattended *runtime.UnattendedInstallConfigV1Alpha1

	for _, d := range tp.Documents() {
		if u, ok := d.(*runtime.UnattendedInstallConfigV1Alpha1); ok {
			unattended = u.DeepCopy()
		}
	}

	if unattended != nil {
		expr, err := cel.ParseBooleanExpression(fmt.Sprintf("disk.dev_path == %q", spec.Disk), celenv.DiskLocator())
		if err != nil {
			return nil, nil, fmt.Errorf("install disk selector: %w", err)
		}

		unattended.Installer.Image = spec.Image
		unattended.ProvisioningSpec.DiskSelector = runtime.DiskSelectorSpec{Match: expr}
	} else {
		if m.MachineInstall == nil {
			m.MachineInstall = &v1alpha1.InstallConfig{}
		}

		m.MachineInstall.InstallDisk = spec.Disk
		m.MachineInstall.InstallDiskSelector = nil
		m.MachineInstall.InstallImage = spec.Image
	}

	if m.MachineNetwork != nil {
		m.MachineNetwork.NetworkInterfaces = nil
		m.MachineNetwork.NetworkHostname = ""

		if !hostnameDoc {
			m.MachineNetwork.NetworkHostname = spec.Hostname
		}
	} else if !hostnameDoc {
		m.MachineNetwork = &v1alpha1.NetworkConfig{NetworkHostname: spec.Hostname}
	}

	docs := []config.Document{v1}

	for _, d := range tp.Documents() {
		switch d.(type) {
		case *v1alpha1.Config, *runtime.UnattendedInstallConfigV1Alpha1:
			continue
		}

		if slices.Contains(machineSpecificKinds, d.Kind()) {
			removed = append(removed, docName(d))

			continue
		}

		docs = append(docs, d)
	}

	if unattended != nil {
		docs = append(docs, unattended)
	}

	if hostnameDoc {
		h := network.NewHostnameConfigV1Alpha1()
		h.ConfigHostname = spec.Hostname
		docs = append(docs, h)
	}

	ct, err := container.New(docs...)
	if err != nil {
		return nil, nil, fmt.Errorf("building config: %w", err)
	}

	if _, err := ct.Validate(metalMode{}); err != nil {
		return nil, nil, fmt.Errorf("the new config is not valid: %w", err)
	}

	return ct, removed, nil
}

func docName(d config.Document) string {
	if n, ok := d.(config.NamedDocument); ok && n.Name() != "" {
		return d.Kind() + " " + n.Name()
	}

	return d.Kind()
}

func encodeConfig(p coreconfig.Provider, redact bool) ([]byte, error) {
	if redact {
		p = p.RedactSecrets("<redacted>")
	}

	return p.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
}

// configChanges lists what differs between two (redacted) configs.
func configChanges(before, after []byte) ([]ConfigChange, error) {
	b, err := drift.Flatten(before)
	if err != nil {
		return nil, err
	}

	a, err := drift.Flatten(after)
	if err != nil {
		return nil, err
	}

	var out []ConfigChange

	for p, v := range b {
		if av, ok := a[p]; !ok || av != v {
			out = append(out, ConfigChange{Path: p, Before: v, After: av})
		}
	}

	for p, v := range a {
		if _, ok := b[p]; !ok {
			out = append(out, ConfigChange{Path: p, After: v})
		}
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })

	return out, nil
}

// PlanJoin builds the config for a machine in maintenance mode from a worker
// template and checks it against the machine. It returns the plan to show and
// the full config, with secrets, to apply; the latter goes only to the machine,
// never to the browser.
func (c *Cluster) PlanJoin(ctx context.Context, req JoinRequest) (*JoinPlan, []byte, error) {
	req.Hostname = strings.TrimSpace(req.Hostname)

	if !hostnameRe.MatchString(req.Hostname) {
		return nil, nil, fmt.Errorf("%q is not a valid hostname: use lowercase letters, digits and '-'", req.Hostname)
	}

	nodes, err := c.kubeNodes(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("listing nodes: %w", err)
	}

	var tmpl *Node

	for i, n := range nodes {
		if n.Name == req.Hostname {
			return nil, nil, fmt.Errorf("a node named %s already exists", req.Hostname)
		}

		if n.Name == req.Template {
			tmpl = &nodes[i]
		}
	}

	if tmpl == nil {
		return nil, nil, fmt.Errorf("template node %q not found", req.Template)
	}

	if tmpl.Role != RoleWorker {
		return nil, nil, errors.New("only workers can be added for now, pick a worker as template")
	}

	// The node list comes from Kubernetes, which doesn't know the Talos
	// version; the installer tag and the version check need it.
	if tmpl.TalosVersion, err = c.TalosVersion(ctx, tmpl.IP); err != nil {
		return nil, nil, fmt.Errorf("reading the Talos version of %s: %w", tmpl.Name, err)
	}

	scan, err := c.ScanMaintenance(ctx, req.IP)
	if err != nil {
		return nil, nil, err
	}

	plan := &JoinPlan{IP: req.IP, Template: tmpl.Name, Hostname: req.Hostname, Disk: req.Disk, Removed: []string{}, Warnings: []string{}}

	if err := checkJoinMachine(scan, tmpl, req.Disk, plan); err != nil {
		return nil, nil, err
	}

	tctx, cancel := nodeCtx(ctx, tmpl.IP, 15*time.Second)
	defer cancel()

	mc, err := safe.StateGetByID[*cfgres.MachineConfig](tctx, c.talos.COSI, cfgres.ActiveID)
	if err != nil {
		return nil, nil, fmt.Errorf("reading config of %s: %w", tmpl.Name, err)
	}

	template, err := encodeConfig(mc.Provider(), false)
	if err != nil {
		return nil, nil, err
	}

	current := installImage(mc.Provider())

	sch, err := c.Schematic(ctx, tmpl.IP)
	if err != nil {
		plan.Warnings = append(plan.Warnings, "could not read the template's Image Factory schematic: "+shortErr(err))
	}

	if sch != nil && scan.SecureBoot != nil {
		// The new machine decides whether it needs a Secure Boot installer.
		s := *sch
		s.SecureBoot = *scan.SecureBoot
		sch = &s
	}

	repo, reason := InstallerChoice(current, sch)
	if repo == "" {
		return nil, nil, fmt.Errorf("%s has no install image to copy", tmpl.Name)
	}

	if plan.InstallImage, err = installerRef(repo, tmpl.TalosVersion); err != nil {
		return nil, nil, err
	}

	plan.ImageReason = "from " + tmpl.Name + ": " + reason

	cfg, removed, err := buildJoinConfig(template, joinSpec{Hostname: req.Hostname, Disk: req.Disk, Image: plan.InstallImage})
	if err != nil {
		return nil, nil, err
	}

	if removed != nil {
		plan.Removed = removed
	}

	for _, d := range cfg.Documents() {
		if slices.Contains(volumeKinds, d.Kind()) {
			plan.Warnings = append(plan.Warnings, "kept "+docName(d)+" from the template; it is created on the new machine's disks that match its selector")
		}
	}

	full, err := encodeConfig(cfg, false)
	if err != nil {
		return nil, nil, err
	}

	redacted, err := encodeConfig(cfg, true)
	if err != nil {
		return nil, nil, err
	}

	redactedTemplate, err := encodeConfig(mc.Provider(), true)
	if err != nil {
		return nil, nil, err
	}

	plan.Config = string(redacted)

	if plan.Changes, err = configChanges(redactedTemplate, redacted); err != nil {
		return nil, nil, err
	}

	return plan, full, nil
}

// checkJoinMachine checks the scanned machine against the template and the
// chosen disk.
func checkJoinMachine(scan *MaintenanceInfo, tmpl *Node, disk string, plan *JoinPlan) error {
	i := slices.IndexFunc(scan.Disks, func(d MaintenanceDisk) bool { return d.DevPath == disk })
	if i < 0 {
		return fmt.Errorf("%s has no disk %q", scan.IP, disk)
	}

	if scan.Disks[i].Readonly {
		return fmt.Errorf("disk %s is read-only", disk)
	}

	switch {
	case scan.Arch == "":
		plan.Warnings = append(plan.Warnings, "the machine's architecture could not be read; make sure it matches "+tmpl.Name+" ("+tmpl.Arch+")")
	case tmpl.Arch != "" && scan.Arch != tmpl.Arch:
		// The installer image carries the template's schematic, including
		// board overlays, so it cannot be used across architectures.
		return fmt.Errorf("the machine is %s but %s is %s; pick a template with the same architecture", scan.Arch, tmpl.Name, tmpl.Arch)
	}

	if scan.TalosVersion != "" && tmpl.TalosVersion != "" && minor(scan.TalosVersion) != minor(tmpl.TalosVersion) {
		plan.Warnings = append(plan.Warnings, fmt.Sprintf(
			"the machine boots Talos %s but the cluster runs %s; it installs %s, but the config is applied by %s first",
			scan.TalosVersion, tmpl.TalosVersion, tmpl.TalosVersion, scan.TalosVersion))
	}

	return nil
}

var talosVersionRe = regexp.MustCompile(`^v\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$`)

// installerRef tags the installer repository with a Talos version. The
// installer refuses references it can't parse only after the disk is wiped,
// so the reference is checked here.
func installerRef(repo, version string) (string, error) {
	if !talosVersionRe.MatchString(version) {
		return "", fmt.Errorf("cannot build the installer image: %q is not a Talos version", version)
	}

	ref := repo + ":" + version
	if _, err := name.ParseReference(ref, name.StrictValidation); err != nil {
		return "", fmt.Errorf("cannot build the installer image %q: %w", ref, err)
	}

	return ref, nil
}

// minor returns "v1.14" for "v1.14.5".
func minor(v string) string {
	parts := strings.SplitN(v, ".", 3)
	if len(parts) < 2 {
		return v
	}

	return parts[0] + "." + parts[1]
}

// installImage returns the configured installer image in either config style.
func installImage(p coreconfig.Provider) string {
	if u := p.UnattendedInstallConfig(); u != nil && u.InstallerImage() != "" {
		return u.InstallerImage()
	}

	if inst := p.Machine().Install(); inst != nil {
		return inst.Image()
	}

	return ""
}

// joinTimeout covers installing to slow media such as SD cards, the reboot and
// the kubelet registering.
const joinTimeout = 30 * time.Minute

// Join applies a planned config to the machine in maintenance mode and waits
// until it has installed Talos, rebooted and joined the cluster as a Ready
// node.
func (c *Cluster) Join(ctx context.Context, plan *JoinPlan, cfg []byte, log Logger) error {
	log("applying the config to %s: hostname %s, Talos installed on %s from %s", plan.IP, plan.Hostname, plan.Disk, plan.InstallImage)

	for _, w := range plan.Warnings {
		log("warning: %s", w)
	}

	actx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	//nolint:gosec // maintenance mode only serves a self-signed certificate
	mc, err := client.New(actx, client.WithEndpoints(plan.IP), client.WithTLSConfig(&tls.Config{InsecureSkipVerify: true}))
	if err != nil {
		return fmt.Errorf("connecting to %s: %w", plan.IP, err)
	}
	defer mc.Close() //nolint:errcheck

	resp, err := mc.ApplyConfiguration(actx, &machineapi.ApplyConfigurationRequest{Data: cfg, Mode: machineapi.ApplyConfigurationRequest_AUTO})
	if err != nil {
		return fmt.Errorf("applying config: %w", maintenanceErr(plan.IP, err))
	}

	if len(resp.Messages) > 0 {
		for _, w := range resp.Messages[0].Warnings {
			log("warning: %s", w)
		}
	}

	log("config accepted; the machine now installs Talos to %s and reboots, which takes a few minutes (longer on SD cards)", plan.Disk)
	log("waiting for %s to join the cluster", plan.Hostname)

	var joined *Node

	err = waitFor(ctx, joinTimeout, 15*time.Second, func() (bool, string) {
		nodes, err := c.kubeNodes(ctx)
		if err != nil {
			return false, "listing nodes: " + shortErr(err)
		}

		for i, n := range nodes {
			if n.Name == plan.Hostname {
				joined = &nodes[i]

				return n.Ready, "registered in Kubernetes, waiting for Ready"
			}
		}

		// The cluster's credentials only work once the installed system runs.
		if _, err := c.TalosVersion(ctx, plan.IP); err == nil {
			return false, "installed and running, waiting for the kubelet to register"
		}

		return false, "installing and rebooting"
	}, log)
	if err != nil {
		return fmt.Errorf("%s did not join: %w", plan.Hostname, err)
	}

	log("✓ %s joined the cluster and is Ready", plan.Hostname)

	if joined != nil && joined.IP != plan.IP {
		log("note: %s now has IP %s, not %s; add a DHCP reservation if the address should stay fixed", plan.Hostname, joined.IP, plan.IP)
	}

	return nil
}
