package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lars/talos-controller/internal/cluster"
)

// The apply body embeds JoinRequest; decode rejects unknown fields, so the
// embedded ones must still be accepted.
func TestJoinApplyBodyDecodes(t *testing.T) {
	var body struct {
		cluster.JoinRequest

		Confirm string `json:"confirm"`
	}

	r := httptest.NewRequest(http.MethodPost, "/api/maintenance/apply",
		strings.NewReader(`{"ip":"192.168.1.30","template":"w1","hostname":"w3","disk":"/dev/sda","confirm":"w3"}`))

	if err := decode(r, &body); err != nil {
		t.Fatal(err)
	}

	if body.IP != "192.168.1.30" || body.Template != "w1" || body.Hostname != "w3" || body.Disk != "/dev/sda" || body.Confirm != "w3" {
		t.Fatalf("decoded %+v", body)
	}
}

func TestJoinNeedsConfiguration(t *testing.T) {
	s := unconfiguredServer(t)

	for path, h := range map[string]http.HandlerFunc{"/api/maintenance/plan": s.handleJoinPlan, "/api/maintenance/apply": s.handleJoinApply} {
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`)))

		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s status = %d", path, rec.Code)
		}
	}
}
