package plugin

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

// ActivityLog is the in-process built-in that mirrors the example
// folder plugin, so the host still has a working plugin if the folder
// copy is missing.
type ActivityLog struct {
	mu    sync.Mutex
	lines []string
}

func NewActivityLog() *ActivityLog { return &ActivityLog{} }

func (a *ActivityLog) Manifest() Manifest {
	return Manifest{
		API:         APIVersion,
		Name:        "tandem.activity",
		Title:       "Activity",
		Description: "Built-in session activity log.",
		Version:     "1.0.0",
		Runtime:     "builtin",
		Required:    false,
		Hooks:       []string{"session-started", "session-ended", "guest-joined", "guest-left", "place-created"},
		Panels:      []Panel{{ID: "activity", Title: "Activity"}},
		Tools:       []Tool{{Name: "tail", Description: "Recent activity"}},
	}
}

func (a *ActivityLog) Hook(event string, payload map[string]any) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.lines = append(a.lines, fmt.Sprintf("%s %s %v", time.Now().UTC().Format(time.RFC3339), event, payload))
	if len(a.lines) > 200 {
		a.lines = a.lines[len(a.lines)-200:]
	}
}

func (a *ActivityLog) Tool(name string, args map[string]any) (any, error) {
	if name != "tail" {
		return nil, fmt.Errorf("unknown tool %s", name)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return strings.Join(a.lines, "\n"), nil
}

func (a *ActivityLog) Panel(id string) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var b strings.Builder
	b.WriteString("<pre>")
	for _, line := range a.lines {
		b.WriteString(htmlEscape(line))
		b.WriteByte('\n')
	}
	b.WriteString("</pre>")
	return b.String(), nil
}

func (a *ActivityLog) Close() {}

func htmlEscape(s string) string {
	s = strings.ReplaceAll(s, "&", "&amp;")
	s = strings.ReplaceAll(s, "<", "&lt;")
	s = strings.ReplaceAll(s, ">", "&gt;")
	return s
}
