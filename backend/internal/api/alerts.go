package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/lars/talos-controller/internal/alerts"
	"github.com/lars/talos-controller/internal/cluster"
)

// AlertSource feeds the alert manager. It returns (nil, nil) while no cluster
// is configured, so a fresh install doesn't alert about missing settings.
func (s *Server) AlertSource(ctx context.Context) (*cluster.Overview, error) {
	s.connMu.RLock()
	c := s.conn
	s.connMu.RUnlock()

	if c == nil {
		return nil, nil
	}

	ov, err := c.Overview(ctx)
	if err != nil {
		return nil, err
	}

	// The dashboard can use this run too.
	s.ovMu.Lock()
	s.ovData, s.ovAt = ov, time.Now()
	s.ovMu.Unlock()

	return ov, nil
}

func (s *Server) alertsOrError(w http.ResponseWriter) *alerts.Manager {
	if s.Alerts == nil {
		writeError(w, http.StatusServiceUnavailable, errors.New("alerts are not running"))
	}

	return s.Alerts
}

func (s *Server) handleAlerts(w http.ResponseWriter, _ *http.Request) {
	if a := s.alertsOrError(w); a != nil {
		writeJSON(w, http.StatusOK, a.Status())
	}
}

func (s *Server) handleAlertConfig(w http.ResponseWriter, _ *http.Request) {
	if a := s.alertsOrError(w); a != nil {
		writeJSON(w, http.StatusOK, a.ConfigView())
	}
}

func (s *Server) handleSaveAlertConfig(w http.ResponseWriter, r *http.Request) {
	a := s.alertsOrError(w)
	if a == nil {
		return
	}

	var u alerts.Update
	if err := decode(r, &u); err != nil {
		writeError(w, http.StatusBadRequest, err)

		return
	}

	v, err := a.SetConfig(u)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)

		return
	}

	writeJSON(w, http.StatusOK, v)
}

func (s *Server) handleAlertTest(w http.ResponseWriter, r *http.Request) {
	a := s.alertsOrError(w)
	if a == nil {
		return
	}

	ctx, cancel := reqCtx(r, 60*time.Second)
	defer cancel()

	res := a.Test(ctx)
	if len(res) == 0 {
		writeError(w, http.StatusBadRequest, errors.New("no notification channel is configured"))

		return
	}

	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAddSilence(w http.ResponseWriter, r *http.Request) {
	a := s.alertsOrError(w)
	if a == nil {
		return
	}

	var body struct {
		Key     string `json:"key"`
		Node    string `json:"node"`
		Minutes int    `json:"minutes"`
		Reason  string `json:"reason"`
	}

	if err := decode(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err)

		return
	}

	sil, err := a.Silence(body.Key, body.Node, body.Reason, time.Duration(body.Minutes)*time.Minute)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)

		return
	}

	writeJSON(w, http.StatusOK, sil)
}

func (s *Server) handleDeleteSilence(w http.ResponseWriter, r *http.Request) {
	a := s.alertsOrError(w)
	if a == nil {
		return
	}

	if !a.Unsilence(r.PathValue("id")) {
		writeError(w, http.StatusNotFound, errors.New("no such silence"))

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handlePushInfo(w http.ResponseWriter, _ *http.Request) {
	if a := s.alertsOrError(w); a != nil {
		writeJSON(w, http.StatusOK, a.PushInfo())
	}
}

func (s *Server) handlePushSubscribe(w http.ResponseWriter, r *http.Request) {
	a := s.alertsOrError(w)
	if a == nil {
		return
	}

	var sub alerts.PushSubscription
	if err := decode(r, &sub); err != nil {
		writeError(w, http.StatusBadRequest, err)

		return
	}

	d, err := a.Subscribe(sub)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)

		return
	}

	writeJSON(w, http.StatusOK, d)
}

func (s *Server) handlePushRemove(w http.ResponseWriter, r *http.Request) {
	a := s.alertsOrError(w)
	if a == nil {
		return
	}

	if !a.RemoveDevice(r.PathValue("id")) {
		writeError(w, http.StatusNotFound, errors.New("no such device"))

		return
	}

	w.WriteHeader(http.StatusNoContent)
}
