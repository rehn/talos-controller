package alerts

import (
	"errors"
	"fmt"
	"net/mail"
	"net/url"
	"strings"
)

// DefaultDelayMinutes is how long a problem must last before it is notified.
const DefaultDelayMinutes = 2

// Config is the notification setup. It holds secrets, so it is only ever
// sent to the browser as a View.
type Config struct {
	DelayMinutes int `json:"delayMinutes"`
	// AppURL, if set, is linked from notifications.
	AppURL string      `json:"appUrl,omitempty"`
	Ntfy   NtfyConfig  `json:"ntfy"`
	Email  EmailConfig `json:"email"`
}

// NtfyConfig posts to an ntfy topic URL such as https://ntfy.sh/my-cluster.
type NtfyConfig struct {
	URL   string `json:"url"`
	Token string `json:"token,omitempty"`
}

// EmailConfig sends mail through an SMTP server.
type EmailConfig struct {
	Host     string   `json:"host"`
	Port     int      `json:"port"`
	Username string   `json:"username,omitempty"`
	Password string   `json:"password,omitempty"`
	From     string   `json:"from"`
	To       []string `json:"to"`
	// TLS is "starttls" (default), "tls" (implicit, usually port 465) or "none".
	TLS string `json:"tls"`
}

func (n NtfyConfig) enabled() bool  { return n.URL != "" }
func (e EmailConfig) enabled() bool { return e.Host != "" && len(e.To) > 0 }

// View is Config without secrets.
type View struct {
	DelayMinutes int    `json:"delayMinutes"`
	AppURL       string `json:"appUrl"`
	Ntfy         struct {
		URL      string `json:"url"`
		TokenSet bool   `json:"tokenSet"`
	} `json:"ntfy"`
	Email struct {
		Host        string   `json:"host"`
		Port        int      `json:"port"`
		Username    string   `json:"username"`
		PasswordSet bool     `json:"passwordSet"`
		From        string   `json:"from"`
		To          []string `json:"to"`
		TLS         string   `json:"tls"`
	} `json:"email"`
}

func (c Config) view() View {
	var v View

	v.DelayMinutes = c.DelayMinutes
	v.AppURL = c.AppURL
	v.Ntfy.URL = c.Ntfy.URL
	v.Ntfy.TokenSet = c.Ntfy.Token != ""
	v.Email.Host = c.Email.Host
	v.Email.Port = c.Email.Port
	v.Email.Username = c.Email.Username
	v.Email.PasswordSet = c.Email.Password != ""
	v.Email.From = c.Email.From
	v.Email.To = append([]string{}, c.Email.To...)
	v.Email.TLS = c.Email.TLS

	return v
}

// Update is what the settings form sends. An empty secret keeps the stored
// one unless the matching Clear flag is set.
type Update struct {
	Config

	ClearNtfyToken     bool `json:"clearNtfyToken"`
	ClearEmailPassword bool `json:"clearEmailPassword"`
}

// apply merges u into old and validates the result.
func (u Update) apply(old Config) (Config, error) {
	c := u.Config

	c.Ntfy.URL = strings.TrimSpace(c.Ntfy.URL)
	c.Email.Host = strings.TrimSpace(c.Email.Host)
	c.AppURL = strings.TrimRight(strings.TrimSpace(c.AppURL), "/")

	if c.Ntfy.Token == "" && !u.ClearNtfyToken {
		c.Ntfy.Token = old.Ntfy.Token
	}

	if c.Email.Password == "" && !u.ClearEmailPassword {
		c.Email.Password = old.Email.Password
	}

	var to []string

	for _, a := range c.Email.To {
		if a = strings.TrimSpace(a); a != "" {
			to = append(to, a)
		}
	}

	c.Email.To = to

	return c.normalized()
}

func (c Config) normalized() (Config, error) {
	if c.DelayMinutes <= 0 {
		c.DelayMinutes = DefaultDelayMinutes
	}

	if c.DelayMinutes > 60 {
		return c, errors.New("delay must be at most 60 minutes")
	}

	if c.AppURL != "" {
		if u, err := url.Parse(c.AppURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return c, errors.New("app URL must be an http(s) URL")
		}
	}

	if c.Ntfy.URL != "" {
		u, err := url.Parse(c.Ntfy.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || strings.Trim(u.Path, "/") == "" {
			return c, errors.New("ntfy URL must be an http(s) URL including the topic, e.g. https://ntfy.sh/my-cluster")
		}
	}

	if c.Email.Host == "" {
		return c, nil
	}

	if c.Email.TLS == "" {
		c.Email.TLS = "starttls"
	}

	switch c.Email.TLS {
	case "starttls", "tls", "none":
	default:
		return c, fmt.Errorf("unknown email TLS mode %q", c.Email.TLS)
	}

	if c.Email.Port == 0 {
		c.Email.Port = map[string]int{"starttls": 587, "tls": 465, "none": 25}[c.Email.TLS]
	}

	if c.Email.Port < 1 || c.Email.Port > 65535 {
		return c, errors.New("email port must be between 1 and 65535")
	}

	if _, err := mail.ParseAddress(c.Email.From); err != nil {
		return c, fmt.Errorf("email from address: %w", err)
	}

	if len(c.Email.To) == 0 {
		return c, errors.New("add at least one email recipient")
	}

	for _, a := range c.Email.To {
		if _, err := mail.ParseAddress(a); err != nil {
			return c, fmt.Errorf("email recipient %q: %w", a, err)
		}
	}

	return c, nil
}
