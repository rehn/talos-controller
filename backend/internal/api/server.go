// Package api exposes the HTTP API and serves the web UI.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/lars/talos-controller/internal/alerts"
	"github.com/lars/talos-controller/internal/auth"
	"github.com/lars/talos-controller/internal/cluster"
	"github.com/lars/talos-controller/internal/jobs"
	"github.com/lars/talos-controller/internal/releases"
	"github.com/lars/talos-controller/internal/settings"
	"github.com/lars/talos-controller/internal/talosctl"
)

// Server wires handlers together.
type Server struct {
	// Version is the build version shown in the UI.
	Version string
	// Talosctl runs the bundled talosctl (Kubernetes upgrades).
	Talosctl *talosctl.Runner
	// KubeWrite enables delete/edit/scale/restart/exec in the Kubernetes browser.
	KubeWrite bool
	// Alerts watches the cluster and notifies; nil disables the alert API.
	Alerts *alerts.Manager

	settings *settings.Store
	auth     *auth.Auth
	jobs     *jobs.Manager
	releases *releases.Checker
	web      fs.FS

	ovMu   sync.Mutex
	ovAt   time.Time
	ovData *cluster.Overview

	connMu  sync.RWMutex
	conn    *cluster.Cluster
	connErr error
}

// New creates the server.
// It tries to connect using the stored settings, but starts fine without any.
func New(ctx context.Context, st *settings.Store, a *auth.Auth, j *jobs.Manager, r *releases.Checker, web fs.FS) *Server {
	s := &Server{settings: st, auth: a, jobs: j, releases: r, web: web}
	_ = s.reconnect(ctx)

	return s
}

// Close releases the cluster connection.
func (s *Server) Close() {
	s.connMu.Lock()
	defer s.connMu.Unlock()

	if s.conn != nil {
		_ = s.conn.Close()
	}
}

// Handler returns the root HTTP handler.
func (s *Server) Handler() http.Handler {
	api := http.NewServeMux()

	api.HandleFunc("GET /api/overview", s.handleOverview)
	api.HandleFunc("GET /api/nodes", s.handleNodes)
	api.HandleFunc("GET /api/nodes/{node}", s.handleNode)
	api.HandleFunc("GET /api/nodes/{node}/services", s.handleServices)
	api.HandleFunc("POST /api/nodes/{node}/services/{id}/restart", s.handleServiceRestart)
	api.HandleFunc("GET /api/nodes/{node}/logs/{service}", s.handleLogs)
	api.HandleFunc("GET /api/nodes/{node}/dmesg", s.handleDmesg)
	api.HandleFunc("GET /api/nodes/{node}/config", s.handleConfig)
	api.HandleFunc("POST /api/nodes/{node}/reboot", s.handleReboot)
	api.HandleFunc("POST /api/nodes/{node}/shutdown", s.handleShutdown)
	api.HandleFunc("GET /api/nodes/{node}/removal", s.handleRemovalCheck)
	api.HandleFunc("POST /api/nodes/{node}/remove", s.handleRemoveNode)
	api.HandleFunc("GET /api/maintenance", s.handleMaintenanceScan)
	api.HandleFunc("POST /api/maintenance/plan", s.handleJoinPlan)
	api.HandleFunc("POST /api/maintenance/apply", s.handleJoinApply)
	api.HandleFunc("GET /api/etcd", s.handleEtcd)
	api.HandleFunc("GET /api/workloads", s.handleWorkloads)
	api.HandleFunc("GET /api/k8s/namespaces", s.handleKubeNamespaces)
	api.HandleFunc("GET /api/k8s/deployments", s.handleKubeDeployments)
	api.HandleFunc("GET /api/k8s/pods", s.handleKubePods)
	api.HandleFunc("GET /api/k8s/pods/{ns}/{name}/logs", s.handleKubePodLogs)
	api.HandleFunc("GET /api/k8s/services", s.handleKubeServices)
	api.HandleFunc("GET /api/k8s/httproutes", s.handleKubeHTTPRoutes)
	api.HandleFunc("GET /api/k8s/configmaps", s.handleKubeConfigMaps)
	api.HandleFunc("GET /api/k8s/configmaps/{ns}/{name}", s.handleKubeConfigMap)
	api.HandleFunc("GET /api/k8s/secrets", s.handleKubeSecrets)
	api.HandleFunc("GET /api/k8s/capabilities", s.handleKubeCapabilities)
	api.HandleFunc("GET /api/k8s/yaml/{kind}/{ns}/{name}", s.handleKubeYAMLGet())
	api.HandleFunc("PUT /api/k8s/yaml/{kind}/{ns}/{name}", s.handleKubeYAMLPut())
	api.HandleFunc("DELETE /api/k8s/resource/{kind}/{ns}/{name}", s.handleKubeDelete())
	api.HandleFunc("POST /api/k8s/deployments/{ns}/{name}/scale", s.handleKubeScale())
	api.HandleFunc("POST /api/k8s/deployments/{ns}/{name}/restart", s.handleKubeRestart())
	api.HandleFunc("GET /api/k8s/pods/{ns}/{name}/exec", s.handleKubeExec)
	api.HandleFunc("POST /api/config/patch", s.handlePatch)
	api.HandleFunc("POST /api/config/rollout", s.handleRollout)
	api.HandleFunc("GET /api/drift", s.handleDrift)
	api.HandleFunc("GET /api/upgrades", s.handleUpgrades)
	api.HandleFunc("GET /api/upgrades/release-notes", s.handleReleaseNotes)
	api.HandleFunc("POST /api/upgrades/talos", s.handleTalosUpgrade)
	api.HandleFunc("POST /api/upgrades/kubernetes", s.handleKubernetesUpgrade)
	api.HandleFunc("GET /api/alerts", s.handleAlerts)
	api.HandleFunc("GET /api/alerts/config", s.handleAlertConfig)
	api.HandleFunc("PUT /api/alerts/config", s.handleSaveAlertConfig)
	api.HandleFunc("POST /api/alerts/test", s.handleAlertTest)
	api.HandleFunc("POST /api/alerts/silences", s.handleAddSilence)
	api.HandleFunc("DELETE /api/alerts/silences/{id}", s.handleDeleteSilence)
	api.HandleFunc("GET /api/alerts/push", s.handlePushInfo)
	api.HandleFunc("POST /api/alerts/push/devices", s.handlePushSubscribe)
	api.HandleFunc("DELETE /api/alerts/push/devices/{id}", s.handlePushRemove)
	api.HandleFunc("GET /api/jobs", s.handleJobs)
	api.HandleFunc("GET /api/jobs/{id}", s.handleJob)
	api.HandleFunc("POST /api/jobs/{id}/cancel", s.handleJobCancel)
	api.HandleFunc("GET /api/settings", s.handleSettings)
	api.HandleFunc("POST /api/settings/talosconfig", s.handleSaveTalosconfig)
	api.HandleFunc("POST /api/settings/talosconfig/delete", s.handleDeleteTalosconfig)
	api.HandleFunc("POST /api/settings/connection", s.handleSaveConnection)
	api.HandleFunc("POST /api/settings/kubeconfig", s.handleSaveKubeconfig)
	api.HandleFunc("POST /api/settings/kubeconfig/delete", s.handleDeleteKubeconfig)
	api.HandleFunc("POST /api/settings/test", s.handleTestConnection)

	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/auth/login", s.auth.LoginHandler)
	mux.HandleFunc("POST /api/auth/logout", s.auth.LogoutHandler)
	mux.HandleFunc("GET /api/auth/me", s.auth.MeHandler)
	mux.HandleFunc("GET /api/version", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"version": s.Version})
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	mux.Handle("/api/", s.auth.Middleware(api))
	mux.Handle("/", s.static())

	return logRequests(securityHeaders(mux))
}

// static serves the exported Next.js app.
func (s *Server) static() http.Handler {
	fileServer := http.FileServerFS(s.web)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(path.Clean(r.URL.Path), "/")

		if p == "" || p == "." {
			fileServer.ServeHTTP(w, r)

			return
		}

		// Exact file, directory index, or "<route>.html".
		if _, err := fs.Stat(s.web, p); err == nil {
			if strings.HasPrefix(p, "_next/static/") {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			}

			fileServer.ServeHTTP(w, r)

			return
		}

		if _, err := fs.Stat(s.web, p+".html"); err == nil {
			r2 := r.Clone(r.Context())
			r2.URL.Path = "/" + p + ".html"
			http.ServeFileFS(w, r2, s.web, p+".html")

			return
		}

		w.WriteHeader(http.StatusNotFound)

		if b, err := fs.ReadFile(s.web, "404.html"); err == nil {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write(b)
		}
	})
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	code int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.code = code
	r.ResponseWriter.WriteHeader(code)
}

// Unwrap lets http.ResponseController reach Hijack and Flush on the real
// writer; without it the pod shell's WebSocket upgrade fails with a 500.
func (r *statusRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, code: 200}
		next.ServeHTTP(rec, r)

		if strings.HasPrefix(r.URL.Path, "/api/") {
			slog.Debug("http", "method", r.Method, "path", r.URL.Path, "status", rec.code, "dur", time.Since(start))
		}
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, err error) {
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	dec.DisallowUnknownFields()

	if err := dec.Decode(v); err != nil {
		return errors.New("invalid request body: " + err.Error())
	}

	return nil
}

func reqCtx(r *http.Request, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), d)
}
