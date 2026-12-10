package cluster

import (
	"errors"
	"strings"
	"testing"
)

func TestMaintenanceErr(t *testing.T) {
	err := maintenanceErr("10.0.0.9", errors.New("rpc error: code = Unavailable desc = connection error: remote error: tls: certificate required"))
	if !errors.Is(err, ErrNotMaintenance) {
		t.Fatalf("configured machine: got %v", err)
	}

	err = maintenanceErr("10.0.0.9", errors.New("rpc error: code = Unavailable desc = connection refused"))
	if errors.Is(err, ErrNotMaintenance) || !strings.Contains(err.Error(), "10.0.0.9: connection refused") {
		t.Fatalf("unreachable machine: got %v", err)
	}
}

func TestScanMaintenanceRejectsNonIP(t *testing.T) {
	c := &Cluster{}
	if _, err := c.ScanMaintenance(t.Context(), "example.com"); err == nil || !strings.Contains(err.Error(), "not an IP") {
		t.Fatalf("got %v", err)
	}
}
