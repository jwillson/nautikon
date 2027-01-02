package watchdog

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// What ntfy takes at most, in bytes.
const longestMessage = 4096

// largest is how much an Alertmanager may send at once. It is enough for thousands of
// alerts.
const largest = 8 << 20

// message is what an Alertmanager sends about some alerts with the same name.
type message struct {
	Status    string  `json:"status"`
	Truncated int     `json:"truncatedAlerts"`
	Alerts    []alert `json:"alerts"`
}

type alert struct {
	Status      string            `json:"status"`
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
}

// where says what the alert is about.
func (a alert) where() string {
	text := ""
	if space := a.Labels["namespace"]; space != "" {
		text = " in " + short(space, 40)
	}
	for _, label := range []string{"instance", "pod", "node"} {
		if name := a.Labels[label]; name != "" {
			return text + ", " + short(name, 60)
		}
	}
	return text
}

// alert writes each alert to the log, and tells people if the cluster can't.
func (w *Watchdog) alert(answer http.ResponseWriter, r *http.Request, c Cluster) {
	var m message
	err := json.NewDecoder(http.MaxBytesReader(answer, r.Body, largest)).Decode(&m)
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		http.Error(answer, "too large", http.StatusRequestEntityTooLarge)
		return
	}
	if err != nil {
		http.Error(answer, "not from an Alertmanager", http.StatusBadRequest)
		return
	}
	worst := ""
	for _, a := range m.Alerts {
		severity := a.Labels["severity"]
		if severity == "critical" || severity == "warning" && worst != "critical" {
			worst = severity
		}
		w.logf("%s: %s is %s (%s)%s: %s", c.Name, short(a.Labels["alertname"], 120), short(a.Status, 20), short(severity, 20), a.where(), short(a.Annotations["summary"], 160))
	}
	if worst == "" || c.Tells {
		return
	}
	name := short(m.Alerts[0].Labels["alertname"], 120)
	if n := len(m.Alerts) + m.Truncated; n > 1 {
		name += fmt.Sprintf(" (%d)", n)
	}
	if err := w.tell(r.Context(), c.Name, name, worst, m.Status == "resolved", m.text()); err != nil {
		http.Error(answer, "nobody can be told at this moment", http.StatusBadGateway) // Alertmanager tries again
	}
}

// text is what people read.
func (m message) text() string {
	const most = 5
	var lines []string
	for _, a := range m.Alerts[:min(most, len(m.Alerts))] {
		line := short(a.Labels["alertname"], 80) + a.where()
		if a.Status != m.Status {
			line += " (" + short(a.Status, 20) + ")"
		}
		lines = append(lines, line)
		for _, name := range []string{"summary", "description"} {
			if text := a.Annotations[name]; text != "" {
				lines = append(lines, "  "+short(text, 200))
			}
		}
	}
	if more := max(0, len(m.Alerts)-most) + m.Truncated; more > 0 {
		lines = append(lines, fmt.Sprintf("and %d more", more))
	}
	return strings.Join(lines, "\n")
}

// short returns the start of a text, on one line.
func short(text string, most int) string {
	letters := []rune(strings.Join(strings.Fields(text), " "))
	return string(letters[:min(most, len(letters))])
}
