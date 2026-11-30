package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"k8s.io/client-go/tools/remotecommand"

	"github.com/lars/talos-controller/internal/cluster"
)

var errWriteDisabled = errors.New("write operations are disabled; set K8S_WRITE=true to enable")

// kubeWrite gates a handler behind K8S_WRITE and validates {kind}/{ns}/{name}.
func (s *Server) kubeWrite(h func(w http.ResponseWriter, r *http.Request, c *cluster.Cluster, kind, ns, name string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.KubeWrite {
			writeError(w, http.StatusForbidden, errWriteDisabled)

			return
		}

		kind, ns, name := r.PathValue("kind"), r.PathValue("ns"), r.PathValue("name")
		if kind == "" {
			kind = "deployments" // routes without {kind} are deployment actions
		}

		if !k8sName.MatchString(ns) || !k8sName.MatchString(name) {
			writeError(w, http.StatusBadRequest, errBadName)

			return
		}

		c := s.cl(w)
		if c == nil {
			return
		}

		h(w, r, c, kind, ns, name)
	}
}

func (s *Server) audit(r *http.Request, action, kind, ns, name string) {
	slog.Info("kubernetes write", "user", s.auth.User(r), "action", action, "kind", kind, "namespace", ns, "name", name)
}

func kubeStatus(err error) int {
	switch {
	case errors.Is(err, cluster.ErrUnsupportedKind):
		return http.StatusBadRequest
	case strings.Contains(err.Error(), "the object has been modified"):
		return http.StatusConflict
	default:
		return http.StatusBadGateway
	}
}

func (s *Server) handleKubeCapabilities(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]bool{"write": s.KubeWrite})
}

func (s *Server) handleKubeDelete() http.HandlerFunc {
	return s.kubeWrite(func(w http.ResponseWriter, r *http.Request, c *cluster.Cluster, kind, ns, name string) {
		ctx, cancel := reqCtx(r, 30*time.Second)
		defer cancel()

		s.audit(r, "delete", kind, ns, name)

		if err := c.KubeDelete(ctx, kind, ns, name); err != nil {
			writeError(w, kubeStatus(err), err)

			return
		}

		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
}

func (s *Server) handleKubeYAMLGet() http.HandlerFunc {
	return s.kubeWrite(func(w http.ResponseWriter, r *http.Request, c *cluster.Cluster, kind, ns, name string) {
		ctx, cancel := reqCtx(r, 15*time.Second)
		defer cancel()

		y, err := c.KubeGetYAML(ctx, kind, ns, name)
		if err != nil {
			writeError(w, kubeStatus(err), err)

			return
		}

		writeJSON(w, http.StatusOK, map[string]string{"yaml": y})
	})
}

func (s *Server) handleKubeYAMLPut() http.HandlerFunc {
	return s.kubeWrite(func(w http.ResponseWriter, r *http.Request, c *cluster.Cluster, kind, ns, name string) {
		var body struct {
			YAML string `json:"yaml"`
		}

		if err := decode(r, &body); err != nil {
			writeError(w, http.StatusBadRequest, err)

			return
		}

		ctx, cancel := reqCtx(r, 30*time.Second)
		defer cancel()

		s.audit(r, "edit", kind, ns, name)

		if err := c.KubeApplyYAML(ctx, kind, ns, name, body.YAML); err != nil {
			writeError(w, kubeStatus(err), err)

			return
		}

		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
}

func (s *Server) handleKubeScale() http.HandlerFunc {
	return s.kubeWrite(func(w http.ResponseWriter, r *http.Request, c *cluster.Cluster, _, ns, name string) {
		var body struct {
			Replicas int32 `json:"replicas"`
		}

		if err := decode(r, &body); err != nil || body.Replicas < 0 || body.Replicas > 1000 {
			writeError(w, http.StatusBadRequest, errors.New("replicas must be between 0 and 1000"))

			return
		}

		ctx, cancel := reqCtx(r, 30*time.Second)
		defer cancel()

		s.audit(r, "scale", "deployments", ns, name)

		if err := c.KubeScale(ctx, ns, name, body.Replicas); err != nil {
			writeError(w, kubeStatus(err), err)

			return
		}

		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
}

func (s *Server) handleKubeRestart() http.HandlerFunc {
	return s.kubeWrite(func(w http.ResponseWriter, r *http.Request, c *cluster.Cluster, _, ns, name string) {
		ctx, cancel := reqCtx(r, 30*time.Second)
		defer cancel()

		s.audit(r, "restart", "deployments", ns, name)

		if err := c.KubeRestart(ctx, ns, name); err != nil {
			writeError(w, kubeStatus(err), err)

			return
		}

		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
}

// ---- exec over WebSocket ----
//
// Client -> server: binary frames are stdin; text frames are JSON
// {"cols":N,"rows":N} resize messages. Server -> client: binary frames are
// terminal output.

var execUpgrader = websocket.Upgrader{
	ReadBufferSize:  4096,
	WriteBufferSize: 4096,
	// Cookies are SameSite=Strict, but WebSockets skip the JSON content-type
	// guard, so require a same-origin Origin header.
	CheckOrigin: func(r *http.Request) bool {
		o := r.Header.Get("Origin")
		if o == "" {
			return true
		}

		u, err := url.Parse(o)

		return err == nil && u.Host == r.Host
	},
}

type sizeQueue chan remotecommand.TerminalSize

func (q sizeQueue) Next() *remotecommand.TerminalSize {
	sz, ok := <-q
	if !ok {
		return nil
	}

	return &sz
}

type wsWriter struct {
	mu sync.Mutex
	ws *websocket.Conn
}

func (w *wsWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if err := w.ws.WriteMessage(websocket.BinaryMessage, p); err != nil {
		return 0, err
	}

	return len(p), nil
}

func (s *Server) handleKubeExec(w http.ResponseWriter, r *http.Request) {
	if !s.KubeWrite {
		writeError(w, http.StatusForbidden, errWriteDisabled)

		return
	}

	ns, name, container := r.PathValue("ns"), r.PathValue("name"), r.URL.Query().Get("container")
	if !k8sName.MatchString(ns) || !k8sName.MatchString(name) || (container != "" && !k8sName.MatchString(container)) {
		writeError(w, http.StatusBadRequest, errBadName)

		return
	}

	c := s.cl(w)
	if c == nil {
		return
	}

	ws, err := execUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return // Upgrade already replied
	}
	defer ws.Close()

	s.audit(r, "exec", "pods", ns, name)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	stdinR, stdinW := io.Pipe()
	sizes := make(sizeQueue, 8)

	go func() {
		defer cancel()
		defer stdinW.Close()

		for {
			typ, msg, err := ws.ReadMessage()
			if err != nil {
				return
			}

			if typ == websocket.BinaryMessage {
				if _, err := stdinW.Write(msg); err != nil {
					return
				}

				continue
			}

			var sz struct {
				Cols uint16 `json:"cols"`
				Rows uint16 `json:"rows"`
			}

			if json.Unmarshal(msg, &sz) == nil && sz.Cols > 0 && sz.Rows > 0 {
				select {
				case sizes <- remotecommand.TerminalSize{Width: sz.Cols, Height: sz.Rows}:
				default:
				}
			}
		}
	}()

	out := &wsWriter{ws: ws}
	shell := []string{"/bin/sh", "-c", "command -v bash >/dev/null 2>&1 && exec bash || exec sh"}

	err = c.KubeExec(ctx, ns, name, container, shell, cluster.ExecIO{Stdin: stdinR, Stdout: out, Resize: sizes})
	if err != nil && ctx.Err() == nil {
		_, _ = out.Write([]byte("\r\n\x1b[31m" + err.Error() + "\x1b[0m\r\n"))
	}

	out.mu.Lock()
	_ = ws.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
	out.mu.Unlock()
}
