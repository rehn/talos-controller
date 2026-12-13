package alerts

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/smtp"
	"strconv"
	"strings"
	"time"
)

// Message is one notification, already worded.
type Message struct {
	Title    string    `json:"title"`
	Body     string    `json:"body"`
	Severity string    `json:"severity"` // fail, warn or resolved
	Created  time.Time `json:"created"`
	// Key is the alert's key, empty for test messages.
	Key string `json:"key,omitempty"`
	// Channels still to deliver to ("ntfy", "email").
	Pending []string `json:"pending"`
}

const severityResolved = "resolved"

func firedMessage(cluster string, a Alert, appURL string) Message {
	body := a.Detail
	if body != "" {
		body += "\n"
	}

	body += "Since " + a.Since.Local().Format("2006-01-02 15:04")

	return Message{Title: prefix(cluster) + a.Title, Body: withLink(body, appURL), Severity: a.Severity, Key: a.Key}
}

func resolvedMessage(cluster string, a Alert, appURL string) Message {
	d := "a moment"
	if a.FiredAt != nil && a.ResolvedAt != nil {
		d = a.ResolvedAt.Sub(a.Since).Round(time.Minute).String()
		d = strings.TrimSuffix(d, "0s")

		if d == "" {
			d = "under a minute"
		}
	}

	return Message{Title: prefix(cluster) + "Resolved: " + a.Title, Body: withLink("Was a problem for "+d+".", appURL), Severity: severityResolved, Key: a.Key}
}

func prefix(cluster string) string {
	if cluster == "" {
		return ""
	}

	return "[" + cluster + "] "
}

func withLink(body, appURL string) string {
	if appURL == "" {
		return body
	}

	return body + "\n\n" + appURL + "/alerts/"
}

var httpClient = &http.Client{Timeout: 15 * time.Second}

func sendNtfy(ctx context.Context, c NtfyConfig, appURL string, m Message) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL, strings.NewReader(m.Body))
	if err != nil {
		return err
	}

	// ntfy decodes RFC 2047 encoded headers, so non-ASCII titles survive.
	req.Header.Set("Title", mime.QEncoding.Encode("utf-8", m.Title))

	switch m.Severity {
	case SeverityFail:
		req.Header.Set("Priority", "high")
		req.Header.Set("Tags", "rotating_light")
	case SeverityWarn:
		req.Header.Set("Priority", "default")
		req.Header.Set("Tags", "warning")
	default:
		req.Header.Set("Priority", "low")
		req.Header.Set("Tags", "white_check_mark")
	}

	if appURL != "" {
		req.Header.Set("Click", appURL+"/alerts/")
	}

	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("ntfy: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 300))

		return fmt.Errorf("ntfy: %s: %s", resp.Status, strings.TrimSpace(string(b)))
	}

	return nil
}

func emailMessage(c EmailConfig, m Message, now time.Time) []byte {
	var b bytes.Buffer

	fmt.Fprintf(&b, "From: %s\r\n", c.From)
	fmt.Fprintf(&b, "To: %s\r\n", strings.Join(c.To, ", "))
	fmt.Fprintf(&b, "Subject: %s\r\n", mime.QEncoding.Encode("utf-8", m.Title))
	fmt.Fprintf(&b, "Date: %s\r\n", now.Format(time.RFC1123Z))
	b.WriteString("MIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: 8bit\r\n\r\n")
	b.WriteString(strings.ReplaceAll(strings.ReplaceAll(m.Body, "\r\n", "\n"), "\n", "\r\n"))
	b.WriteString("\r\n")

	return b.Bytes()
}

func sendEmail(ctx context.Context, c EmailConfig, m Message) error {
	addr := net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
	d := &net.Dialer{Timeout: 15 * time.Second}

	var (
		conn net.Conn
		err  error
	)

	if c.TLS == "tls" {
		conn, err = (&tls.Dialer{NetDialer: d, Config: &tls.Config{ServerName: c.Host, MinVersion: tls.VersionTLS12}}).DialContext(ctx, "tcp", addr)
	} else {
		conn, err = d.DialContext(ctx, "tcp", addr)
	}

	if err != nil {
		return fmt.Errorf("email: %w", err)
	}

	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	} else {
		_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	}

	cl, err := smtp.NewClient(conn, c.Host)
	if err != nil {
		_ = conn.Close()

		return fmt.Errorf("email: %w", err)
	}
	defer cl.Close() //nolint:errcheck

	if c.TLS == "starttls" {
		if ok, _ := cl.Extension("STARTTLS"); !ok {
			return errors.New("email: server does not offer STARTTLS")
		}

		if err := cl.StartTLS(&tls.Config{ServerName: c.Host, MinVersion: tls.VersionTLS12}); err != nil {
			return fmt.Errorf("email: starttls: %w", err)
		}
	}

	if c.Username != "" {
		// net/smtp refuses PLAIN auth over an unencrypted connection to anything
		// but localhost, which is what we want.
		if err := cl.Auth(smtp.PlainAuth("", c.Username, c.Password, c.Host)); err != nil {
			return fmt.Errorf("email: auth: %w", err)
		}
	}

	from := c.From
	if a, err := parseAddr(c.From); err == nil {
		from = a
	}

	if err := cl.Mail(from); err != nil {
		return fmt.Errorf("email: %w", err)
	}

	for _, to := range c.To {
		if a, err := parseAddr(to); err == nil {
			to = a
		}

		if err := cl.Rcpt(to); err != nil {
			return fmt.Errorf("email: recipient %s: %w", to, err)
		}
	}

	w, err := cl.Data()
	if err != nil {
		return fmt.Errorf("email: %w", err)
	}

	if _, err := w.Write(emailMessage(c, m, time.Now())); err != nil {
		return fmt.Errorf("email: %w", err)
	}

	if err := w.Close(); err != nil {
		return fmt.Errorf("email: %w", err)
	}

	return cl.Quit()
}
