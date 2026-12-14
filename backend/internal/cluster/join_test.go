package cluster

import (
	"strings"
	"testing"
	"time"

	coreconfig "github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/generate"
	"github.com/siderolabs/talos/pkg/machinery/config/generate/secrets"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	"github.com/siderolabs/talos/pkg/machinery/config/types/v1alpha1"
)

const (
	testImage    = "factory.talos.dev/metal-installer/" + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" + ":v1.14.5"
	extraNetwork = `---
apiVersion: v1alpha1
kind: LinkConfig
name: enp1s0
addresses:
  - address: 192.168.1.21/24
---
apiVersion: v1alpha1
kind: UserVolumeConfig
name: data
provisioning:
  diskSelector:
    match: disk.transport == "nvme"
  maxSize: 50GiB
`
)

// workerTemplate generates a worker config as an existing node would have it.
func workerTemplate(t *testing.T, contract *coreconfig.VersionContract, patch func(*v1alpha1.Config)) []byte {
	t.Helper()

	b, err := secrets.NewBundle(secrets.NewFixedClock(time.Now()), contract)
	if err != nil {
		t.Fatal(err)
	}

	in, err := generate.NewInput("home", "https://10.0.0.10:6443", "v1.34.0",
		generate.WithSecretsBundle(b), generate.WithVersionContract(contract),
		generate.WithInstallDisk("/dev/mmcblk0"), generate.WithInstallImage("ghcr.io/siderolabs/installer:v1.14.5"))
	if err != nil {
		t.Fatal(err)
	}

	p, err := in.Config(machine.TypeWorker)
	if err != nil {
		t.Fatal(err)
	}

	if patch != nil {
		if p, err = p.PatchV1Alpha1(func(c *v1alpha1.Config) error { patch(c); return nil }); err != nil {
			t.Fatal(err)
		}
	}

	out, err := encodeConfig(p, false)
	if err != nil {
		t.Fatal(err)
	}

	return out
}

func TestBuildJoinConfigCurrentStyle(t *testing.T) {
	tmpl := append(workerTemplate(t, coreconfig.TalosVersionCurrent, func(c *v1alpha1.Config) {
		c.MachineConfig.MachineCertSANs = []string{"192.168.1.21"}
	}), extraNetwork...)

	tp, err := configloader.NewFromBytes(tmpl)
	if err != nil {
		t.Fatal(err)
	}

	if tp.UnattendedInstallConfig() == nil || !tp.Has("HostnameConfig") {
		t.Fatal("expected a Talos 1.14 style template with UnattendedInstallConfig and HostnameConfig")
	}

	cfg, removed, err := buildJoinConfig(tmpl, joinSpec{Hostname: "w3", Disk: "/dev/sda", Image: testImage})
	if err != nil {
		t.Fatal(err)
	}

	if got := cfg.UnattendedInstallConfig(); got.InstallerImage() != testImage || got.VolumeSelector().String() != `disk.dev_path == "/dev/sda"` {
		t.Fatalf("install: %q %q", got.InstallerImage(), got.VolumeSelector().String())
	}

	if h := cfg.NetworkHostnameConfig(); h == nil || h.Hostname() != "w3" {
		t.Fatalf("hostname config %+v", h)
	}

	if len(cfg.Machine().Security().CertSANs()) != 0 {
		t.Fatalf("certSANs kept: %v", cfg.Machine().Security().CertSANs())
	}

	if strings.Join(removed, ",") != "HostnameConfig,LinkConfig enp1s0" {
		t.Fatalf("removed %v", removed)
	}

	if !cfg.Has("UserVolumeConfig") || !cfg.Has("ResolverConfig") {
		t.Fatal("cluster-wide documents were dropped")
	}

	// The node must join the same cluster: secrets carry over unchanged.
	if cfg.Machine().Security().Token() != tp.Machine().Security().Token() || cfg.Cluster().Token().ID() != tp.Cluster().Token().ID() {
		t.Fatal("secrets differ from the template")
	}
}

func TestBuildJoinConfigLegacyStyle(t *testing.T) {
	tmpl := workerTemplate(t, coreconfig.TalosVersion1_11, func(c *v1alpha1.Config) {
		c.MachineConfig.MachineNetwork = &v1alpha1.NetworkConfig{
			NetworkHostname:   "w1",
			NetworkInterfaces: v1alpha1.NetworkDeviceList{{DeviceInterface: "eth0", DeviceAddresses: []string{"192.168.1.21/24"}}},
		}
	})

	cfg, removed, err := buildJoinConfig(tmpl, joinSpec{Hostname: "w3", Disk: "/dev/sda", Image: testImage})
	if err != nil {
		t.Fatal(err)
	}

	raw := cfg.RawV1Alpha1().MachineConfig
	if raw.MachineNetwork.NetworkHostname != "w3" || len(raw.MachineNetwork.NetworkInterfaces) != 0 {
		t.Fatalf("network %+v", raw.MachineNetwork)
	}

	if raw.MachineInstall.InstallDisk != "/dev/sda" || raw.MachineInstall.InstallImage != testImage {
		t.Fatalf("install %+v", raw.MachineInstall)
	}

	if cfg.Has("HostnameConfig") || len(removed) != 0 {
		t.Fatalf("unexpected documents: removed %v", removed)
	}
}

func TestJoinPlanNeverShowsSecrets(t *testing.T) {
	tmpl := workerTemplate(t, coreconfig.TalosVersionCurrent, nil)

	cfg, _, err := buildJoinConfig(tmpl, joinSpec{Hostname: "w3", Disk: "/dev/sda", Image: testImage})
	if err != nil {
		t.Fatal(err)
	}

	full, _ := encodeConfig(cfg, false)
	redacted, _ := encodeConfig(cfg, true)
	token := cfg.Machine().Security().Token()

	if !strings.Contains(string(full), token) {
		t.Fatal("full config lacks the machine token")
	}

	if strings.Contains(string(redacted), token) || strings.Contains(string(redacted), cfg.Cluster().Token().Secret()) {
		t.Fatal("redacted config contains secrets")
	}

	tp, _ := configloader.NewFromBytes(tmpl)
	before, _ := encodeConfig(tp, true)

	changes, err := configChanges(before, redacted)
	if err != nil {
		t.Fatal(err)
	}

	paths := []string{}
	for _, c := range changes {
		paths = append(paths, c.Path)

		if strings.Contains(c.Before+c.After, token) {
			t.Fatal("change list contains secrets")
		}
	}

	if !strings.Contains(strings.Join(paths, " "), "hostname") || !strings.Contains(strings.Join(paths, " "), "installer") {
		t.Fatalf("changes %v", paths)
	}
}

func TestCheckJoinMachine(t *testing.T) {
	scan := &MaintenanceInfo{
		IP: "192.168.1.30", Arch: "arm64", TalosVersion: "v1.13.2",
		Disks: []MaintenanceDisk{{DevPath: "/dev/sda"}, {DevPath: "/dev/sdb", Readonly: true}},
	}
	tmpl := &Node{Name: "w1", Arch: "arm64", TalosVersion: "v1.14.5"}

	plan := &JoinPlan{}
	if err := checkJoinMachine(scan, tmpl, "/dev/sda", plan); err != nil || len(plan.Warnings) != 1 {
		t.Fatalf("err %v, warnings %v", err, plan.Warnings)
	}

	if err := checkJoinMachine(scan, tmpl, "/dev/sdc", &JoinPlan{}); err == nil {
		t.Error("missing disk accepted")
	}

	if err := checkJoinMachine(scan, tmpl, "/dev/sdb", &JoinPlan{}); err == nil {
		t.Error("read-only disk accepted")
	}

	amd := &Node{Name: "w2", Arch: "amd64", TalosVersion: "v1.14.5"}
	if err := checkJoinMachine(scan, amd, "/dev/sda", &JoinPlan{}); err == nil {
		t.Error("architecture mismatch accepted")
	}
}

func TestHostnameRe(t *testing.T) {
	for h, ok := range map[string]bool{"w3": true, "worker-03": true, "W3": false, "-w3": false, "w_3": false, "": false} {
		if hostnameRe.MatchString(h) != ok {
			t.Errorf("%q: want %v", h, ok)
		}
	}
}

func TestInstallerRef(t *testing.T) {
	repo := "factory.talos.dev/metal-installer/0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	if got, err := installerRef(repo, "v1.14.5"); err != nil || got != repo+":v1.14.5" {
		t.Fatalf("got %q, %v", got, err)
	}

	if _, err := installerRef(repo, "v1.15.0-beta.1"); err != nil {
		t.Errorf("pre-release rejected: %v", err)
	}

	// An unknown version used to produce "repo:", which the installer only
	// rejected after wiping the disk.
	for _, v := range []string{"", "1.14.5", "latest"} {
		if _, err := installerRef(repo, v); err == nil {
			t.Errorf("version %q accepted", v)
		}
	}

	if _, err := installerRef("Factory.talos.dev/UPPER", "v1.14.5"); err == nil {
		t.Error("invalid repository accepted")
	}
}
