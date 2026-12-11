package alerts

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lars/talos-controller/internal/cluster"
	"github.com/lars/talos-controller/internal/jobs"
)

func node(name string, reachable, ready bool) cluster.Node {
	return cluster.Node{Name: name, IP: "10.0.0." + name[len(name)-1:], Reachable: reachable, Ready: ready, InKubernetes: true}
}

func healthyOverview() *cluster.Overview {
	return &cluster.Overview{
		ClusterName: "home",
		Nodes:       []cluster.Node{node("cp1", true, true), node("w1", true, true), node("w2", true, true)},
		Etcd:        cluster.EtcdInfo{Members: []cluster.EtcdMember{{Hostname: "cp1", Healthy: true}}, Leader: "cp1"},
	}
}

func keys(fs []Finding) []string {
	out := []string{}
	for _, f := range fs {
		out = append(out, f.Key)
	}

	return out
}

func TestFindings(t *testing.T) {
	ov := healthyOverview()
	ov.Nodes[1] = node("w1", false, false)
	ov.Nodes[1].Error = "connection refused"
	ov.Nodes[2] = node("w2", true, false)
	ov.Checks = []cluster.Check{
		{ID: "services", Status: cluster.StatusFail, Items: []string{"w1/kubelet: Waiting", "cp1/etcd: Failed (boom)"}},
		{ID: "disk", Status: cluster.StatusWarn, Items: []string{"w2 /var: 90% used"}},
		{ID: "version-skew", Status: cluster.StatusWarn, Items: []string{"Talos v1: w1"}},
		{ID: "workloads", Status: cluster.StatusWarn, Items: []string{"pod default/web: CrashLoopBackOff"}},
	}

	got, unknown := findings(ov)

	want := "node-down:w1 node-notready:w2 service:cp1/etcd disk:w2 /var workload:pod default/web"
	if strings.Join(keys(got), " ") != want {
		t.Fatalf("got %q\nwant %q", strings.Join(keys(got), " "), want)
	}

	if got[0].Node != "w1" || got[3].Node != "w2" || got[4].Node != "" {
		t.Fatalf("nodes: %+v", got)
	}

	if unknown("node-notready:w2") {
		t.Fatal("kube state is known here")
	}
}

func TestItemSeverity(t *testing.T) {
	if diskSeverity("w2 /var: 96% used") != SeverityFail || diskSeverity("w2 /var: 90% used") != SeverityWarn {
		t.Fatal("disk severity")
	}

	if workloadSeverity("pod kube-system/coredns-1: CrashLoopBackOff") != SeverityFail || workloadSeverity("pod default/web: Pending") != SeverityWarn {
		t.Fatal("workload severity")
	}
}

func TestFindingsKubeUnavailable(t *testing.T) {
	ov := healthyOverview()
	for i := range ov.Nodes {
		ov.Nodes[i].InKubernetes = false
	}

	got, unknown := findings(ov)
	if strings.Join(keys(got), " ") != "kubernetes-api" {
		t.Fatalf("got %v", keys(got))
	}

	if !unknown("node-notready:w2") || unknown("node-down:w2") {
		t.Fatal("NotReady must be unknown without the Kubernetes API, node-down must not")
	}
}

func TestFindingsEtcd(t *testing.T) {
	ov := healthyOverview()
	ov.Nodes[0] = node("cp1", false, false)
	ov.Etcd = cluster.EtcdInfo{Members: []cluster.EtcdMember{{Hostname: "cp1"}, {Hostname: "cp2"}, {Hostname: "cp3", Healthy: true}}}

	got, _ := findings(ov)
	if strings.Join(keys(got), " ") != "node-down:cp1 etcd-member:cp2 etcd-quorum" {
		t.Fatalf("got %v", keys(got))
	}
}

func TestEvaluateDelayAndResolve(t *testing.T) {
	active := map[string]*Alert{}
	none := func(*Alert) bool { return false }
	t0 := time.Date(2026, 1, 1, 3, 0, 0, 0, time.UTC)
	f := []Finding{{Key: "node-down:w1", Node: "w1", Severity: SeverityFail}}

	if fired, _ := evaluate(active, f, nil, none, 2*time.Minute, t0); len(fired) != 0 {
		t.Fatal("fired before the delay")
	}

	if fired, _ := evaluate(active, f, nil, none, 2*time.Minute, t0.Add(time.Minute)); len(fired) != 0 {
		t.Fatal("fired before the delay")
	}

	if fired, _ := evaluate(active, f, nil, none, 2*time.Minute, t0.Add(2*time.Minute)); len(fired) != 1 {
		t.Fatal("did not fire after the delay")
	}

	if fired, _ := evaluate(active, f, nil, none, 2*time.Minute, t0.Add(3*time.Minute)); len(fired) != 0 {
		t.Fatal("fired twice")
	}

	_, resolved := evaluate(active, nil, nil, none, 2*time.Minute, t0.Add(4*time.Minute))
	if len(resolved) != 1 || len(active) != 0 {
		t.Fatalf("resolved %v, active %v", resolved, active)
	}
}

func TestEvaluateBlipIsNotNotified(t *testing.T) {
	active := map[string]*Alert{}
	none := func(*Alert) bool { return false }
	t0 := time.Now()
	f := []Finding{{Key: "node-down:w1"}}

	evaluate(active, f, nil, none, 2*time.Minute, t0)

	fired, resolved := evaluate(active, nil, nil, none, 2*time.Minute, t0.Add(time.Minute))
	if len(fired)+len(resolved) != 0 || len(active) != 0 {
		t.Fatal("a short blip must neither fire nor resolve")
	}
}

func TestEvaluateUnknownKeepsAlert(t *testing.T) {
	active := map[string]*Alert{}
	none := func(*Alert) bool { return false }
	t0 := time.Now()

	evaluate(active, []Finding{{Key: "node-notready:w1"}}, nil, none, 0, t0)

	_, resolved := evaluate(active, nil, func(string) bool { return true }, none, 0, t0.Add(time.Minute))
	if len(resolved) != 0 || len(active) != 1 {
		t.Fatal("an unknown state must not resolve the alert")
	}
}

func TestEvaluateSilenceRestartsDelay(t *testing.T) {
	active := map[string]*Alert{}
	silenced := true
	sil := func(*Alert) bool { return silenced }
	t0 := time.Now()
	f := []Finding{{Key: "node-notready:w1", Node: "w1"}}

	evaluate(active, f, nil, sil, 2*time.Minute, t0)

	if fired, _ := evaluate(active, f, nil, sil, 2*time.Minute, t0.Add(10*time.Minute)); len(fired) != 0 {
		t.Fatal("fired while silenced")
	}

	silenced = false

	if fired, _ := evaluate(active, f, nil, sil, 2*time.Minute, t0.Add(11*time.Minute)); len(fired) != 0 {
		t.Fatal("must wait the delay again after the silence ends")
	}

	if fired, _ := evaluate(active, f, nil, sil, 2*time.Minute, t0.Add(13*time.Minute)); len(fired) != 1 {
		t.Fatal("did not fire after the silence and delay")
	}
}

type fakeJobs []jobs.Job

func (f fakeJobs) RunningJobs() []jobs.Job { return f }

type sent struct {
	mu   sync.Mutex
	msgs []string
	fail bool
}

func (s *sent) send(_ context.Context, _ Config, ch string, m Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.fail {
		return errors.New("down")
	}

	s.msgs = append(s.msgs, ch+": "+m.Title)

	return nil
}

func newTestManager(t *testing.T, ov **cluster.Overview, j Jobs) (*Manager, *sent) {
	t.Helper()

	m := New(t.TempDir(), func(context.Context) (*cluster.Overview, error) { return *ov, nil }, j)
	s := &sent{}
	m.send = s.send

	if _, err := m.SetConfig(Update{Config: Config{Ntfy: NtfyConfig{URL: "https://ntfy.example/topic"}}}); err != nil {
		t.Fatal(err)
	}

	return m, s
}

func TestManagerNotifiesAndPersists(t *testing.T) {
	ov := healthyOverview()
	ov.Nodes[1] = node("w1", false, false)

	m, s := newTestManager(t, &ov, nil)
	t0 := time.Now()

	m.Tick(t.Context(), t0)
	m.Tick(t.Context(), t0.Add(2*time.Minute))

	if strings.Join(s.msgs, "|") != "ntfy: [home] Node w1 is unreachable" {
		t.Fatalf("got %q", s.msgs)
	}

	// A restart must not notify the same alert again.
	m2 := New(filepathDir(m.statePath), m.source, nil)
	m2.send = s.send
	m2.Tick(t.Context(), t0.Add(3*time.Minute))

	ov = healthyOverview()
	m2.Tick(t.Context(), t0.Add(4*time.Minute))

	if len(s.msgs) != 2 || s.msgs[1] != "ntfy: [home] Resolved: Node w1 is unreachable" {
		t.Fatalf("got %q", s.msgs)
	}

	if st := m2.Status(); len(st.Active) != 0 || len(st.History) != 1 {
		t.Fatalf("status %+v", st)
	}
}

func filepathDir(p string) string { return p[:strings.LastIndex(p, "/")] }

func TestManagerRetriesFailedDelivery(t *testing.T) {
	ov := healthyOverview()
	ov.Nodes[1] = node("w1", false, false)

	m, s := newTestManager(t, &ov, nil)
	t0 := time.Now()
	s.fail = true

	m.Tick(t.Context(), t0)
	m.Tick(t.Context(), t0.Add(2*time.Minute))

	if st := m.Status(); st.Undelivered != 1 || st.NotifyError == "" {
		t.Fatalf("status %+v", st)
	}

	s.fail = false
	m.Tick(t.Context(), t0.Add(3*time.Minute))

	if len(s.msgs) != 1 || m.Status().Undelivered != 0 {
		t.Fatalf("got %q", s.msgs)
	}
}

func TestManagerJobSilences(t *testing.T) {
	ov := healthyOverview()
	ov.Nodes[1] = node("w1", false, false)

	running := fakeJobs{{Kind: "reboot", Nodes: []string{"w1"}}}
	m, s := newTestManager(t, &ov, &running)
	t0 := time.Now()

	m.Tick(t.Context(), t0)
	m.Tick(t.Context(), t0.Add(5*time.Minute))

	if len(s.msgs) != 0 {
		t.Fatalf("notified during a job: %q", s.msgs)
	}

	if st := m.Status(); len(st.JobSilenced) != 1 || !st.Active[0].Silenced {
		t.Fatalf("status %+v", st)
	}

	// An exclusive job without nodes (rolling upgrade) holds back everything.
	running = fakeJobs{{Kind: "talos-upgrade", Exclusive: true}}
	m.Tick(t.Context(), t0.Add(10*time.Minute))

	running = nil
	m.Tick(t.Context(), t0.Add(11*time.Minute))
	m.Tick(t.Context(), t0.Add(13*time.Minute))

	if len(s.msgs) != 1 {
		t.Fatalf("got %q", s.msgs)
	}
}

func TestManagerSilenceUntilHealthy(t *testing.T) {
	ov := healthyOverview()
	ov.Nodes[1] = node("w1", false, false)

	m, s := newTestManager(t, &ov, nil)

	if _, err := m.Silence("", "w1", "shut down", 0); err != nil {
		t.Fatal(err)
	}

	t0 := time.Now()
	m.Tick(t.Context(), t0.Add(10*time.Minute))
	m.Tick(t.Context(), t0.Add(20*time.Minute))

	if len(s.msgs) != 0 {
		t.Fatalf("notified while silenced: %q", s.msgs)
	}

	ov = healthyOverview()
	m.Tick(t.Context(), t0.Add(30*time.Minute))

	if st := m.Status(); len(st.Silences) != 0 {
		t.Fatalf("silence not lifted: %+v", st.Silences)
	}
}

func TestManagerClusterUnreachableKeepsAlerts(t *testing.T) {
	ov := healthyOverview()
	ov.Nodes[1] = node("w1", false, false)

	var srcErr error

	m := New(t.TempDir(), func(context.Context) (*cluster.Overview, error) { return ov, srcErr }, nil)
	s := &sent{}
	m.send = s.send
	_, _ = m.SetConfig(Update{Config: Config{Ntfy: NtfyConfig{URL: "https://ntfy.example/topic"}}})

	t0 := time.Now()
	m.Tick(t.Context(), t0)
	m.Tick(t.Context(), t0.Add(2*time.Minute))

	srcErr = errors.New("timeout")
	m.Tick(t.Context(), t0.Add(3*time.Minute))

	if len(s.msgs) != 1 {
		t.Fatalf("an unreachable cluster must not resolve the node alert: %q", s.msgs)
	}

	if st := m.Status(); len(st.Active) != 2 {
		t.Fatalf("active %+v", st.Active)
	}
}

func TestConfigSecretsAndValidation(t *testing.T) {
	old := Config{Ntfy: NtfyConfig{URL: "https://ntfy.sh/a", Token: "tk_secret"}, Email: EmailConfig{Password: "pw"}}

	c, err := Update{Config: Config{Ntfy: NtfyConfig{URL: " https://ntfy.sh/b "}}}.apply(old)
	if err != nil || c.Ntfy.Token != "tk_secret" || c.Ntfy.URL != "https://ntfy.sh/b" || c.DelayMinutes != DefaultDelayMinutes {
		t.Fatalf("keep token: %+v %v", c, err)
	}

	c, _ = Update{Config: Config{Ntfy: NtfyConfig{URL: "https://ntfy.sh/b"}}, ClearNtfyToken: true}.apply(old)
	if c.Ntfy.Token != "" {
		t.Fatal("token not cleared")
	}

	v := old.view()
	if !v.Ntfy.TokenSet || !v.Email.PasswordSet {
		t.Fatalf("view %+v", v)
	}

	for name, u := range map[string]Update{
		"ntfy without topic": {Config: Config{Ntfy: NtfyConfig{URL: "https://ntfy.sh/"}}},
		"ntfy not http":      {Config: Config{Ntfy: NtfyConfig{URL: "ftp://x/y"}}},
		"email no recipient": {Config: Config{Email: EmailConfig{Host: "smtp.x", From: "a@x"}}},
		"email bad from":     {Config: Config{Email: EmailConfig{Host: "smtp.x", From: "nope", To: []string{"b@x"}}}},
		"email bad tls":      {Config: Config{Email: EmailConfig{Host: "smtp.x", From: "a@x", To: []string{"b@x"}, TLS: "ssl"}}},
		"delay too long":     {Config: Config{DelayMinutes: 120}},
	} {
		if _, err := u.apply(Config{}); err == nil {
			t.Errorf("%s: want error", name)
		}
	}

	c, err = Update{Config: Config{Email: EmailConfig{Host: "smtp.x", From: "Alerts <a@x>", To: []string{" b@x ", ""}, TLS: "tls"}}}.apply(Config{})
	if err != nil || c.Email.Port != 465 || len(c.Email.To) != 1 || c.Email.To[0] != "b@x" {
		t.Fatalf("email defaults: %+v %v", c.Email, err)
	}
}

func TestSendNtfy(t *testing.T) {
	var got *http.Request

	var body string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		b, _ := io.ReadAll(r.Body)
		body = string(b)
	}))
	defer srv.Close()

	err := sendNtfy(t.Context(), NtfyConfig{URL: srv.URL + "/topic", Token: "tk_1"}, "https://tc.local", Message{Title: "[home] Node w1 är nere", Body: "details", Severity: SeverityFail})
	if err != nil {
		t.Fatal(err)
	}

	if got.URL.Path != "/topic" || got.Header.Get("Authorization") != "Bearer tk_1" || got.Header.Get("Priority") != "high" ||
		got.Header.Get("Click") != "https://tc.local/alerts/" || !strings.HasPrefix(got.Header.Get("Title"), "=?utf-8?q?") || body != "details" {
		t.Fatalf("request %v %q", got.Header, body)
	}
}

func TestSendNtfyError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "forbidden topic", http.StatusForbidden)
	}))
	defer srv.Close()

	err := sendNtfy(t.Context(), NtfyConfig{URL: srv.URL + "/t"}, "", Message{Title: "x"})
	if err == nil || !strings.Contains(err.Error(), "forbidden topic") {
		t.Fatalf("got %v", err)
	}
}

func TestEmailMessage(t *testing.T) {
	b := string(emailMessage(EmailConfig{From: "a@x", To: []string{"b@x", "c@x"}}, Message{Title: "Nod nere ✗", Body: "line1\nline2"}, time.Unix(0, 0)))

	for _, want := range []string{"To: b@x, c@x\r\n", "Subject: =?utf-8?q?", "\r\n\r\nline1\r\nline2\r\n"} {
		if !strings.Contains(b, want) {
			t.Fatalf("missing %q in %q", want, b)
		}
	}
}
