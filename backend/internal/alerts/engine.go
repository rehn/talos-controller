package alerts

import (
	"sort"
	"time"
)

// Alert is a finding tracked over time.
type Alert struct {
	Finding

	// Since is when the problem was first seen, or when a silence on it ended.
	Since      time.Time  `json:"since"`
	FiredAt    *time.Time `json:"firedAt,omitempty"`
	ResolvedAt *time.Time `json:"resolvedAt,omitempty"`
	Silenced   bool       `json:"silenced,omitempty"`
}

// Silence holds back notifications for one alert key or every alert of a node.
type Silence struct {
	ID        string    `json:"id"`
	Key       string    `json:"key,omitempty"`
	Node      string    `json:"node,omitempty"`
	Reason    string    `json:"reason,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	// Until is when the silence ends. Zero means it ends once the node has no
	// problems any more (used after an intended shutdown).
	Until time.Time `json:"until,omitzero"`
}

func (s Silence) matches(a *Alert) bool {
	return (s.Key != "" && s.Key == a.Key) || (s.Node != "" && s.Node == a.Node)
}

// evaluate advances the tracked alerts with this run's findings and returns
// the alerts that fired and those that resolved.
func evaluate(active map[string]*Alert, found []Finding, unknown func(string) bool, silenced func(*Alert) bool, delay time.Duration, now time.Time) (fired, resolved []Alert) {
	seen := map[string]bool{}

	for _, f := range found {
		if seen[f.Key] {
			continue
		}

		seen[f.Key] = true

		a, ok := active[f.Key]
		if !ok {
			a = &Alert{Since: now}
			active[f.Key] = a
		}

		a.Finding = f
		a.Silenced = silenced(a)

		if a.FiredAt != nil {
			continue
		}

		// The delay counts from the end of a silence, so a node that is still
		// coming back when a reboot job finishes gets the usual grace period.
		if a.Silenced {
			a.Since = now

			continue
		}

		if now.Sub(a.Since) >= delay {
			t := now
			a.FiredAt = &t
			fired = append(fired, *a)
		}
	}

	for key, a := range active {
		if seen[key] || (unknown != nil && unknown(key)) {
			continue
		}

		delete(active, key)

		if a.FiredAt != nil {
			t := now
			a.ResolvedAt = &t
			resolved = append(resolved, *a)
		}
	}

	sort.Slice(fired, func(i, j int) bool { return fired[i].Key < fired[j].Key })
	sort.Slice(resolved, func(i, j int) bool { return resolved[i].Key < resolved[j].Key })

	return fired, resolved
}
