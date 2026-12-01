package cluster

import "testing"

func TestImageTag(t *testing.T) {
	cases := map[string]string{
		"ghcr.io/siderolabs/installer:v1.14.5":         "v1.14.5",
		"factory.talos.dev/installer/abc123:v1.13.4":   "v1.13.4",
		"registry.local:5000/talos/installer:v1.12.0":  "v1.12.0",
		"registry.local:5000/talos/installer":          "",
		"ghcr.io/siderolabs/installer@sha256:deadbeef": "",
	}
	for in, want := range cases {
		if got := ImageTag(in); got != want {
			t.Errorf("ImageTag(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestReplaceTag(t *testing.T) {
	cases := map[string]string{
		"factory.talos.dev/installer/abc123:v1.13.4":   "factory.talos.dev/installer/abc123:v1.14.5",
		"registry.local:5000/talos/installer":          "registry.local:5000/talos/installer:v1.14.5",
		"ghcr.io/siderolabs/installer@sha256:deadbeef": "ghcr.io/siderolabs/installer:v1.14.5",
	}
	for in, want := range cases {
		if got := ReplaceTag(in, "v1.14.5"); got != want {
			t.Errorf("ReplaceTag(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestInstallerRepo(t *testing.T) {
	const (
		rpi   = "ee21ef4a5ef808a9b7484cc0dda0f25075021691c8c09a276591eedb638ea1f9"
		other = "376567988ad370138ad8b2698212367b8edcb69b5fd68c80be1f2ec7d603b4ba"
	)

	cases := []struct {
		name    string
		current string
		s       *SchematicInfo
		want    string
	}{
		{"no schematic keeps config", "registry.local:5000/talos/installer:v1.13.0", nil, "registry.local:5000/talos/installer"},
		{"no schematic no config", "", nil, ""},
		{"generic ghcr image uses running schematic", "ghcr.io/siderolabs/installer:v1.13.0", &SchematicInfo{ID: rpi}, "factory.talos.dev/metal-installer/" + rpi},
		{"empty config uses running schematic", "", &SchematicInfo{ID: rpi, Factory: "factory.talos.dev"}, "factory.talos.dev/metal-installer/" + rpi},
		{"factory config keeps kind, takes running schematic", "factory.talos.dev/installer/" + other + ":v1.13.0", &SchematicInfo{ID: rpi}, "factory.talos.dev/installer/" + rpi},
		{"self-hosted factory keeps host", "factory.local:8080/metal-installer/" + other + ":v1.13.0", &SchematicInfo{ID: rpi, Factory: "factory.talos.dev"}, "factory.local:8080/metal-installer/" + rpi},
		{"self-hosted factory from node", "ghcr.io/siderolabs/installer:v1.13.0", &SchematicInfo{ID: rpi, Factory: "factory.local:8080"}, "factory.local:8080/metal-installer/" + rpi},
		{"secureboot config keeps kind", "factory.talos.dev/metal-installer-secureboot/" + other + ":v1.13.0", &SchematicInfo{ID: rpi}, "factory.talos.dev/metal-installer-secureboot/" + rpi},
		{"secureboot node fixes plain factory kind", "factory.talos.dev/metal-installer/" + other + ":v1.13.0", &SchematicInfo{ID: rpi, SecureBoot: true}, "factory.talos.dev/metal-installer-secureboot/" + rpi},
		{"secureboot node with generic config", "ghcr.io/siderolabs/installer:v1.13.0", &SchematicInfo{ID: rpi, SecureBoot: true}, "factory.talos.dev/metal-installer-secureboot/" + rpi},
		{"secureboot node already secureboot kind", "factory.talos.dev/aws-installer-secureboot/" + other + ":v1.13.0", &SchematicInfo{ID: rpi, SecureBoot: true}, "factory.talos.dev/aws-installer-secureboot/" + rpi},
	}
	for _, tc := range cases {
		if got := InstallerRepo(tc.current, tc.s); got != tc.want {
			t.Errorf("%s: InstallerRepo(%q) = %q, want %q", tc.name, tc.current, got, tc.want)
		}
	}
}

func TestValidatePatch(t *testing.T) {
	if err := ValidatePatch("machine:\n  time:\n    servers: [pool.ntp.org]\n"); err != nil {
		t.Fatalf("valid strategic patch rejected: %v", err)
	}
	if err := ValidatePatch("- op: add\n  path: /machine/network/hostname\n  value: foo\n"); err != nil {
		t.Fatalf("valid json6902 patch rejected: %v", err)
	}
	if err := ValidatePatch("@/etc/passwd"); err == nil {
		t.Fatal("file reference accepted")
	}
	if err := ValidatePatch("   "); err == nil {
		t.Fatal("empty patch accepted")
	}
}

func TestParseApplyMode(t *testing.T) {
	for _, m := range []string{"", "auto", "no-reboot", "staged", "try", "reboot"} {
		if _, err := ParseApplyMode(m); err != nil {
			t.Errorf("mode %q: %v", m, err)
		}
	}
	if _, err := ParseApplyMode("yolo"); err == nil {
		t.Error("unknown mode accepted")
	}
}
