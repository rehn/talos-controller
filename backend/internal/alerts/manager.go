package alerts

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/mail"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lars/talos-controller/internal/cluster"
	"github.com/lars/talos-controller/internal/jobs"
)

const (
	maxHistory = 100
	// Undelivered notifications are dropped after this, so a long outage of
	// the notification service doesn't end in a flood of stale messages.
	outboxTTL = time.Hour
	// A silence that lasts until a node is healthy again holds at least this
	// long, so it isn't lifted before the node has actually gone down.
	untilHealthyMin = 5 * time.Minute
)

// Source returns the current cluster overview, or (nil, nil) when no cluster
// is configured.
type Source func(ctx context.Context) (*cluster.Overview, error)

// Jobs lists the running background jobs.
type Jobs interface {
	RunningJobs() []jobs.Job
}

type state struct {
	Active   map[string]*Alert `json:"active"`
	History  []Alert           `json:"history"`
	Silences []Silence         `json:"silences"`
	Outbox   []Message         `json:"outbox"`
}

// Status is what the alerts page shows.
type Status struct {
	Active       []Alert   `json:"active"`
	History      []Alert   `json:"history"`
	Silences     []Silence `json:"silences"`
	JobSilenced  []string  `json:"jobSilenced"`
	LastRun      time.Time `json:"lastRun,omitzero"`
	LastError    string    `json:"lastError,omitempty"`
	NotifyError  string    `json:"notifyError,omitempty"`
	Undelivered  int       `json:"undelivered"`
	DelayMinutes int       `json:"delayMinutes"`
	Channels     []string  `json:"channels"`
}

// Manager evaluates alerts periodically and sends notifications.
type Manager struct {
	source Source
	jobs   Jobs

	cfgPath   string
	statePath string
	pushPath  string

	// send delivers one message to one channel; replaced in tests.
	send func(ctx context.Context, cfg Config, channel string, m Message) error

	mu          sync.Mutex
	cfg         Config
	st          state
	push        pushState
	cluster     string
	lastRun     time.Time
	lastErr     string
	notifyErr   string
	jobSilenced []string
}

// New creates a Manager that keeps its config and state under dataDir.
func New(dataDir string, source Source, j Jobs) *Manager {
	m := &Manager{
		source:    source,
		jobs:      j,
		cfgPath:   filepath.Join(dataDir, "alerts-config.json"),
		statePath: filepath.Join(dataDir, "alerts.json"),
		pushPath:  filepath.Join(dataDir, "alerts-push.json"),
		st:        state{Active: map[string]*Alert{}},
	}

	m.send = m.deliver
	m.loadPush()

	m.cfg, _ = Config{}.normalized()

	if b, err := os.ReadFile(m.cfgPath); err == nil {
		var c Config
		if err := json.Unmarshal(b, &c); err == nil {
			if c, err = c.normalized(); err == nil {
				m.cfg = c
			}
		}
	}

	if b, err := os.ReadFile(m.statePath); err == nil {
		_ = json.Unmarshal(b, &m.st)
	}

	if m.st.Active == nil {
		m.st.Active = map[string]*Alert{}
	}

	return m
}

func (m *Manager) deliver(ctx context.Context, cfg Config, channel string, msg Message) error {
	switch {
	case channel == "ntfy":
		return sendNtfy(ctx, cfg.Ntfy, cfg.AppURL, msg)
	case channel == "email":
		return sendEmail(ctx, cfg.Email, msg)
	case strings.HasPrefix(channel, pushPrefix):
		return m.deliverPush(ctx, cfg, strings.TrimPrefix(channel, pushPrefix), msg)
	default:
		return errors.New("unknown channel " + channel)
	}
}

// targetsLocked lists where a new message goes: the configured channels and
// every push device.
func (m *Manager) targetsLocked() []string {
	return append(m.cfg.channels(), m.pushTargetsLocked()...)
}

// channelNamesLocked is targetsLocked for people: push devices count once.
func (m *Manager) channelNamesLocked() []string {
	out := m.cfg.channels()
	if len(m.push.Devices) > 0 {
		out = append(out, "push")
	}

	return out
}

func (c Config) channels() []string {
	out := []string{}

	if c.Ntfy.enabled() {
		out = append(out, "ntfy")
	}

	if c.Email.enabled() {
		out = append(out, "email")
	}

	return out
}

// Run evaluates every interval until ctx is done.
func (m *Manager) Run(ctx context.Context, interval time.Duration) {
	// Give the cluster connection a moment after startup.
	select {
	case <-ctx.Done():
		return
	case <-time.After(30 * time.Second):
	}

	t := time.NewTicker(interval)
	defer t.Stop()

	for {
		m.Tick(ctx, time.Now())

		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Tick runs one evaluation and delivers pending notifications.
func (m *Manager) Tick(ctx context.Context, now time.Time) {
	cctx, cancel := context.WithTimeout(ctx, 50*time.Second)
	ov, err := m.source(cctx)

	cancel()

	if err == nil && ov == nil {
		return
	}

	var running []jobs.Job
	if m.jobs != nil {
		running = m.jobs.RunningJobs()
	}

	m.mu.Lock()

	m.lastRun = now

	var (
		found   []Finding
		unknown func(string) bool
	)

	if err != nil {
		m.lastErr = err.Error()
		found = []Finding{{Key: "cluster-unreachable", Severity: SeverityFail, Title: "The cluster cannot be reached", Detail: err.Error()}}
		// Without an overview nothing else is known, so keep everything as is.
		unknown = func(key string) bool { return key != "cluster-unreachable" }
	} else {
		m.lastErr = ""
		m.cluster = ov.ClusterName
		found, unknown = findings(ov)
	}

	silenced, jobNodes, allByJob := m.silencer(running, now)

	fired, resolved := evaluate(m.st.Active, found, unknown, silenced, time.Duration(m.cfg.DelayMinutes)*time.Minute, now)

	if err == nil {
		m.liftHealthySilences(found, now)
	}

	m.jobSilenced = jobNodes
	if allByJob {
		m.jobSilenced = []string{"*"}
	}

	channels := m.targetsLocked()

	for _, a := range fired {
		m.queue(firedMessage(m.cluster, a, m.cfg.AppURL), channels, now)
	}

	for _, a := range resolved {
		m.st.History = append([]Alert{a}, m.st.History...)
		m.queue(resolvedMessage(m.cluster, a, m.cfg.AppURL), channels, now)
	}

	if len(m.st.History) > maxHistory {
		m.st.History = m.st.History[:maxHistory]
	}

	m.persistLocked()
	m.mu.Unlock()

	m.flush(ctx, now)
}

// silencer returns the silence check for this run, plus which nodes running
// jobs hold back (all of them when allByJob).
func (m *Manager) silencer(running []jobs.Job, now time.Time) (func(*Alert) bool, []string, bool) {
	kept := m.st.Silences[:0]

	for _, s := range m.st.Silences {
		if s.Until.IsZero() || now.Before(s.Until) {
			kept = append(kept, s)
		}
	}

	m.st.Silences = kept

	byJob := map[string]bool{}
	allByJob := false

	for _, j := range running {
		if len(j.Nodes) == 0 && j.Exclusive {
			allByJob = true
		}

		for _, n := range j.Nodes {
			byJob[n] = true
		}
	}

	nodes := make([]string, 0, len(byJob))
	for n := range byJob {
		nodes = append(nodes, n)
	}

	sort.Strings(nodes)

	silences := append([]Silence{}, m.st.Silences...)

	return func(a *Alert) bool {
		if allByJob || (a.Node != "" && byJob[a.Node]) {
			return true
		}

		for _, s := range silences {
			if s.matches(a) {
				return true
			}
		}

		return false
	}, nodes, allByJob
}

func (m *Manager) liftHealthySilences(found []Finding, now time.Time) {
	troubled := map[string]bool{}
	for _, f := range found {
		if f.Node != "" {
			troubled[f.Node] = true
		}
	}

	kept := m.st.Silences[:0]

	for _, s := range m.st.Silences {
		if s.Until.IsZero() && s.Node != "" && !troubled[s.Node] && now.Sub(s.CreatedAt) >= untilHealthyMin {
			continue
		}

		kept = append(kept, s)
	}

	m.st.Silences = kept
}

func (m *Manager) queue(msg Message, channels []string, now time.Time) {
	if len(channels) == 0 {
		return
	}

	msg.Created = now
	msg.Pending = append([]string{}, channels...)
	m.st.Outbox = append(m.st.Outbox, msg)
}

// flush tries to deliver everything in the outbox, keeping what fails for the
// next run.
func (m *Manager) flush(ctx context.Context, now time.Time) {
	m.mu.Lock()
	cfg := m.cfg
	outbox := m.st.Outbox
	m.st.Outbox = nil
	m.mu.Unlock()

	var (
		keep    []Message
		lastErr error
	)

	for _, msg := range outbox {
		if now.Sub(msg.Created) > outboxTTL {
			slog.Warn("dropping undelivered alert notification", "title", msg.Title)

			continue
		}

		var still []string

		for _, ch := range msg.Pending {
			sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			err := m.send(sctx, cfg, ch, msg)

			cancel()

			if errors.Is(err, errPushGone) {
				slog.Info("removing push device that is no longer subscribed", "channel", ch)
				m.RemoveDevice(strings.TrimPrefix(ch, pushPrefix))

				continue
			}

			if err != nil {
				slog.Warn("alert notification failed", "channel", ch, "err", err)
				lastErr = err
				still = append(still, ch)
			}
		}

		if len(still) > 0 {
			msg.Pending = still
			keep = append(keep, msg)
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	// Messages queued while sending go after the ones that are still pending.
	m.st.Outbox = append(keep, m.st.Outbox...)

	if lastErr != nil {
		m.notifyErr = lastErr.Error()
	} else if len(outbox) > 0 {
		m.notifyErr = ""
	}

	m.persistLocked()
}

func (m *Manager) persistLocked() {
	b, err := json.Marshal(m.st)
	if err != nil {
		return
	}

	writeFile(m.statePath, b)
}

func writeFile(path string, b []byte) {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		slog.Warn("saving alerts", "path", path, "err", err)

		return
	}

	_ = os.Rename(tmp, path)
}

// Status returns the current alerts for the UI.
func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()

	st := Status{
		Active: []Alert{}, History: append([]Alert{}, m.st.History...), Silences: append([]Silence{}, m.st.Silences...),
		JobSilenced: append([]string{}, m.jobSilenced...), LastRun: m.lastRun, LastError: m.lastErr,
		NotifyError: m.notifyErr, Undelivered: len(m.st.Outbox), DelayMinutes: m.cfg.DelayMinutes, Channels: m.channelNamesLocked(),
	}

	for _, a := range m.st.Active {
		st.Active = append(st.Active, *a)
	}

	sort.Slice(st.Active, func(i, j int) bool {
		if (st.Active[i].FiredAt != nil) != (st.Active[j].FiredAt != nil) {
			return st.Active[i].FiredAt != nil
		}

		return st.Active[i].Since.Before(st.Active[j].Since)
	})

	return st
}

// ConfigView returns the notification settings without secrets.
func (m *Manager) ConfigView() View {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.cfg.view()
}

// SetConfig validates and stores new notification settings.
func (m *Manager) SetConfig(u Update) (View, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	c, err := u.apply(m.cfg)
	if err != nil {
		return View{}, err
	}

	b, err := json.Marshal(c)
	if err != nil {
		return View{}, err
	}

	writeFile(m.cfgPath, b)
	m.cfg = c

	return c.view(), nil
}

// Test sends a test notification to every configured channel and returns the
// result per channel ("" = delivered).
func (m *Manager) Test(ctx context.Context) map[string]string {
	m.mu.Lock()
	cfg := m.cfg
	name := m.cluster
	targets := m.targetsLocked()
	devices := map[string]string{}

	for _, d := range m.push.Devices {
		devices[pushPrefix+d.ID] = d.Name
	}

	m.mu.Unlock()

	msg := Message{
		Title: prefix(name) + "Test notification", Severity: SeverityWarn, Created: time.Now(),
		Body: withLink("Alerts from Talos Controller reach you here.", cfg.AppURL),
	}

	out := map[string]string{}

	for _, ch := range targets {
		sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := m.send(sctx, cfg, ch, msg)

		cancel()

		label := ch
		if name, ok := devices[ch]; ok {
			label = "push to " + name
		}

		if errors.Is(err, errPushGone) {
			m.RemoveDevice(strings.TrimPrefix(ch, pushPrefix))
		}

		out[label] = ""
		if err != nil {
			out[label] = err.Error()
		}
	}

	return out
}

// Silence adds a silence for an alert key or a node. A zero duration on a
// node silence lasts until the node is healthy again.
func (m *Manager) Silence(key, node, reason string, d time.Duration) (Silence, error) {
	if (key == "") == (node == "") {
		return Silence{}, errors.New("silence either an alert or a node")
	}

	if d < 0 || d > 7*24*time.Hour || (d == 0 && node == "") {
		return Silence{}, errors.New("silence for between a minute and 7 days")
	}

	id := make([]byte, 6)
	_, _ = rand.Read(id)

	now := time.Now()
	s := Silence{ID: hex.EncodeToString(id), Key: key, Node: node, Reason: reason, CreatedAt: now}

	if d > 0 {
		s.Until = now.Add(d)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	m.st.Silences = append(m.st.Silences, s)
	m.persistLocked()

	return s, nil
}

// Unsilence removes a silence. It reports whether it existed.
func (m *Manager) Unsilence(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	for i, s := range m.st.Silences {
		if s.ID == id {
			m.st.Silences = append(m.st.Silences[:i], m.st.Silences[i+1:]...)
			m.persistLocked()

			return true
		}
	}

	return false
}

func parseAddr(s string) (string, error) {
	a, err := mail.ParseAddress(s)
	if err != nil {
		return "", err
	}

	return a.Address, nil
}
