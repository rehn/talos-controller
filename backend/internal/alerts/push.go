package alerts

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	webpush "github.com/SherClockHolmes/webpush-go"
)

const (
	pushPrefix     = "push:"
	maxPushDevices = 20
	// Push services cap the encrypted payload at 4 KB.
	maxPushBody = 1000
	// Push services want a contact for the sender. Without an https app URL
	// the project page is the best we have.
	defaultPushSubscriber = "https://github.com/rehn/talos-controller"
)

// errPushGone means the push service no longer knows the device (the app was
// removed or notifications were turned off), so retrying is pointless.
var errPushGone = errors.New("push: the device is no longer subscribed")

// pushState is stored in alerts-push.json: the key pair this install signs
// push messages with, and the devices that receive them.
type pushState struct {
	PublicKey  string       `json:"publicKey"`
	PrivateKey string       `json:"privateKey"`
	Devices    []PushDevice `json:"devices"`
}

// PushDevice is a browser that subscribed to Web Push notifications.
type PushDevice struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Endpoint  string    `json:"endpoint"`
	P256dh    string    `json:"p256dh"`
	Auth      string    `json:"auth"`
	CreatedAt time.Time `json:"createdAt"`
}

// PushDeviceView is a device without its encryption keys.
type PushDeviceView struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Endpoint  string    `json:"endpoint"`
	CreatedAt time.Time `json:"createdAt"`
}

// PushInfo is what the browser needs to subscribe and list devices.
type PushInfo struct {
	PublicKey string           `json:"publicKey"`
	Devices   []PushDeviceView `json:"devices"`
}

// PushSubscription is the browser's PushSubscription.toJSON() plus a name.
type PushSubscription struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
	Name string `json:"name"`
}

func (d PushDevice) view() PushDeviceView {
	return PushDeviceView{ID: d.ID, Name: d.Name, Endpoint: d.Endpoint, CreatedAt: d.CreatedAt}
}

func (s PushSubscription) validate() error {
	u, err := url.Parse(s.Endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return errors.New("push endpoint must be an https URL")
	}

	if b, err := decodeKey(s.Keys.P256dh); err != nil || len(b) != 65 {
		return errors.New("invalid p256dh key")
	}

	if b, err := decodeKey(s.Keys.Auth); err != nil || len(b) != 16 {
		return errors.New("invalid auth secret")
	}

	return nil
}

func decodeKey(s string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
}

// ensureKeys creates the VAPID key pair on first use. Changing it would
// invalidate every subscription, so it is kept for the life of the data dir.
func (p *pushState) ensureKeys() (bool, error) {
	if p.PublicKey != "" && p.PrivateKey != "" {
		return false, nil
	}

	priv, pub, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		return false, err
	}

	p.PrivateKey, p.PublicKey, p.Devices = priv, pub, nil

	return true, nil
}

// PushInfo returns the public key and the subscribed devices.
func (m *Manager) PushInfo() PushInfo {
	m.mu.Lock()
	defer m.mu.Unlock()

	info := PushInfo{PublicKey: m.push.PublicKey, Devices: []PushDeviceView{}}
	for _, d := range m.push.Devices {
		info.Devices = append(info.Devices, d.view())
	}

	return info
}

// Subscribe adds a device, or updates it when the endpoint is already known.
func (m *Manager) Subscribe(s PushSubscription) (PushDeviceView, error) {
	if err := s.validate(); err != nil {
		return PushDeviceView{}, err
	}

	name := strings.TrimSpace(s.Name)
	if name == "" {
		name = "Browser"
	}

	if utf8.RuneCountInString(name) > 60 {
		name = string([]rune(name)[:60])
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.push.PublicKey == "" {
		return PushDeviceView{}, errors.New("push keys are missing, see the server log")
	}

	for i, d := range m.push.Devices {
		if d.Endpoint == s.Endpoint {
			d.Name, d.P256dh, d.Auth = name, s.Keys.P256dh, s.Keys.Auth
			m.push.Devices[i] = d
			m.persistPushLocked()

			return d.view(), nil
		}
	}

	if len(m.push.Devices) >= maxPushDevices {
		return PushDeviceView{}, fmt.Errorf("at most %d devices can receive push notifications", maxPushDevices)
	}

	id := make([]byte, 6)
	_, _ = rand.Read(id)

	d := PushDevice{
		ID: hex.EncodeToString(id), Name: name, Endpoint: s.Endpoint,
		P256dh: s.Keys.P256dh, Auth: s.Keys.Auth, CreatedAt: time.Now(),
	}

	m.push.Devices = append(m.push.Devices, d)
	m.persistPushLocked()

	return d.view(), nil
}

// RemoveDevice unsubscribes a device. It reports whether it existed.
func (m *Manager) RemoveDevice(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	for i, d := range m.push.Devices {
		if d.ID == id {
			m.push.Devices = append(m.push.Devices[:i], m.push.Devices[i+1:]...)
			m.persistPushLocked()

			return true
		}
	}

	return false
}

func (m *Manager) persistPushLocked() {
	b, err := json.Marshal(m.push)
	if err != nil {
		return
	}

	writeFile(m.pushPath, b)
}

// pushTargetsLocked returns one delivery target per device, so a device that
// fails is retried without repeating the message on the others.
func (m *Manager) pushTargetsLocked() []string {
	out := make([]string, 0, len(m.push.Devices))
	for _, d := range m.push.Devices {
		out = append(out, pushPrefix+d.ID)
	}

	return out
}

func (m *Manager) deliverPush(ctx context.Context, cfg Config, id string, msg Message) error {
	m.mu.Lock()
	keys := m.push

	var (
		dev   PushDevice
		found bool
	)

	for _, d := range m.push.Devices {
		if d.ID == id {
			dev, found = d, true
		}
	}

	m.mu.Unlock()

	if !found {
		return errPushGone
	}

	return sendPush(ctx, keys, pushSubscriber(cfg.AppURL), dev, msg)
}

func pushSubscriber(appURL string) string {
	if strings.HasPrefix(appURL, "https://") {
		return appURL
	}

	return defaultPushSubscriber
}

// pushPayload is read by the service worker (frontend/public/sw.js).
type pushPayload struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	// Tag makes the resolved notification replace the one that fired.
	Tag string `json:"tag,omitempty"`
	URL string `json:"url"`
}

func sendPush(ctx context.Context, keys pushState, subscriber string, d PushDevice, m Message) error {
	body := m.Body
	if len(body) > maxPushBody {
		body = strings.ToValidUTF8(body[:maxPushBody], "") + "…"
	}

	payload, err := json.Marshal(pushPayload{Title: m.Title, Body: body, Tag: m.Key, URL: "/alerts/"})
	if err != nil {
		return err
	}

	urgency := webpush.UrgencyNormal

	switch m.Severity {
	case SeverityFail:
		urgency = webpush.UrgencyHigh
	case severityResolved:
		urgency = webpush.UrgencyLow
	}

	sub := &webpush.Subscription{Endpoint: d.Endpoint, Keys: webpush.Keys{P256dh: d.P256dh, Auth: d.Auth}}

	resp, err := webpush.SendNotificationWithContext(ctx, payload, sub, &webpush.Options{
		HTTPClient:      httpClient,
		Subscriber:      subscriber,
		VAPIDPublicKey:  keys.PublicKey,
		VAPIDPrivateKey: keys.PrivateKey,
		TTL:             int(outboxTTL.Seconds()),
		Urgency:         urgency,
	})
	if err != nil {
		return fmt.Errorf("push: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	switch {
	case resp.StatusCode == 404 || resp.StatusCode == 410:
		return errPushGone
	case resp.StatusCode/100 != 2:
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 300))

		return fmt.Errorf("push to %s: %s: %s", d.Name, resp.Status, strings.TrimSpace(string(b)))
	}

	return nil
}

func (m *Manager) loadPush() {
	var p pushState

	if b, err := os.ReadFile(m.pushPath); err == nil {
		_ = json.Unmarshal(b, &p)
	}

	created, err := p.ensureKeys()
	if err != nil {
		slog.Error("creating web push keys", "err", err)
	}

	m.push = p

	if created {
		m.persistPushLocked()
	}
}
