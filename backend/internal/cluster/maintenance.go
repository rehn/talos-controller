package cluster

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"time"

	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/siderolabs/talos/pkg/machinery/client"
	"github.com/siderolabs/talos/pkg/machinery/resources/block"
	"github.com/siderolabs/talos/pkg/machinery/resources/network"
	"github.com/siderolabs/talos/pkg/machinery/resources/runtime"
)

// MaintenanceInfo describes a machine waiting in Talos maintenance mode.
type MaintenanceInfo struct {
	IP           string            `json:"ip"`
	TalosVersion string            `json:"talosVersion,omitempty"`
	Arch         string            `json:"arch,omitempty"`
	SecureBoot   *bool             `json:"secureBoot,omitempty"`
	Links        []MaintenanceLink `json:"links"`
	Disks        []MaintenanceDisk `json:"disks"`
	// Errors lists the parts that could not be read; the rest is still valid.
	Errors []string `json:"errors"`
}

// MaintenanceLink is a physical network interface.
type MaintenanceLink struct {
	Name   string `json:"name"`
	MAC    string `json:"mac"`
	Up     bool   `json:"up"`
	Driver string `json:"driver,omitempty"`
}

// MaintenanceDisk is a disk Talos could be installed on.
type MaintenanceDisk struct {
	DevPath    string `json:"devPath"`
	Size       uint64 `json:"size"`
	Model      string `json:"model,omitempty"`
	Serial     string `json:"serial,omitempty"`
	Transport  string `json:"transport,omitempty"`
	Rotational bool   `json:"rotational"`
	Readonly   bool   `json:"readonly"`
}

// ErrNotMaintenance means the machine answered but requires a client
// certificate, i.e. it already has a machine config.
var ErrNotMaintenance = errors.New("the machine does not accept an unauthenticated connection, so it is not in maintenance mode (is it already configured?)")

// ScanMaintenance connects to a machine in maintenance mode and reads what is
// needed to add it to the cluster. Maintenance mode has no client
// authentication and a self-signed certificate, so this cannot verify which
// machine answers; it only reads.
func (c *Cluster) ScanMaintenance(ctx context.Context, ip string) (*MaintenanceInfo, error) {
	if net.ParseIP(ip) == nil {
		return nil, fmt.Errorf("%q is not an IP address", ip)
	}

	if nodes, err := c.kubeNodes(ctx); err == nil {
		for _, n := range nodes {
			if n.IP == ip {
				return nil, fmt.Errorf("%s is already node %s", ip, n.Name)
			}
		}
	}

	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	//nolint:gosec // maintenance mode only serves a self-signed certificate
	mc, err := client.New(cctx, client.WithEndpoints(ip), client.WithTLSConfig(&tls.Config{InsecureSkipVerify: true}))
	if err != nil {
		return nil, fmt.Errorf("connecting to %s: %w", ip, err)
	}
	defer mc.Close() //nolint:errcheck

	info := &MaintenanceInfo{IP: ip, Links: []MaintenanceLink{}, Disks: []MaintenanceDisk{}, Errors: []string{}}

	// Disks are what every maintenance-mode machine serves, so a failure here
	// decides whether the scan as a whole failed.
	disks, err := safe.StateListAll[*block.Disk](cctx, mc.COSI)
	if err != nil {
		return nil, maintenanceErr(ip, err)
	}

	for d := range disks.All() {
		s := d.TypedSpec()
		if s.CDROM || s.Size == 0 {
			continue
		}

		info.Disks = append(info.Disks, MaintenanceDisk{
			DevPath: s.DevPath, Size: s.Size, Model: s.Model, Serial: s.Serial,
			Transport: s.Transport, Rotational: s.Rotational, Readonly: s.Readonly,
		})
	}

	sort.Slice(info.Disks, func(i, j int) bool { return info.Disks[i].DevPath < info.Disks[j].DevPath })

	if v, err := mc.Version(cctx); err != nil {
		info.Errors = append(info.Errors, "version: "+shortErr(err))
	} else if len(v.Messages) > 0 && v.Messages[0].Version != nil {
		info.TalosVersion = v.Messages[0].Version.Tag
		info.Arch = v.Messages[0].Version.Arch
	}

	if links, err := safe.StateListAll[*network.LinkStatus](cctx, mc.COSI); err != nil {
		info.Errors = append(info.Errors, "network links: "+shortErr(err))
	} else {
		for l := range links.All() {
			s := l.TypedSpec()
			if !s.Physical() {
				continue
			}

			// The permanent address survives bonding and MAC randomisation, so it
			// is the one a DHCP reservation must use.
			mac := s.PermanentAddr.String()
			if len(s.PermanentAddr) == 0 {
				mac = s.HardwareAddr.String()
			}

			info.Links = append(info.Links, MaintenanceLink{Name: l.Metadata().ID(), MAC: mac, Up: s.LinkState, Driver: s.Driver})
		}

		sort.Slice(info.Links, func(i, j int) bool { return info.Links[i].Name < info.Links[j].Name })
	}

	if st, err := safe.StateGetByID[*runtime.SecurityState](cctx, mc.COSI, runtime.SecurityStateID); err != nil {
		info.Errors = append(info.Errors, "secure boot state: "+shortErr(err))
	} else {
		sb := st.TypedSpec().SecureBoot
		info.SecureBoot = &sb
	}

	return info, nil
}

func maintenanceErr(ip string, err error) error {
	s := err.Error()

	for _, hint := range []string{"certificate required", "bad certificate", "Unauthenticated"} {
		if strings.Contains(s, hint) {
			return ErrNotMaintenance
		}
	}

	return fmt.Errorf("no maintenance-mode Talos API at %s: %s", ip, shortErr(err))
}
