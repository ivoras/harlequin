package tui

import (
	"context"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/ivoras/harlequin/internal/shared/types"
)

// handleEffort shows or sets the reasoning effort sent with prompts; a new pick
// is saved to the user's config so every client starts with it.
func (m *Model) handleEffort(args []string) tea.Cmd {
	if len(args) == 0 {
		cur := m.effort
		if cur == "" {
			cur = "the model's default"
		}
		return infoCmd("reasoning effort: " + cur + " (change with /effort low|medium|high)")
	}
	e := strings.ToLower(args[0])
	if !types.ValidReasoningEffort(e) {
		return infoCmd("usage: /effort low|medium|high")
	}
	m.effort = e
	return func() tea.Msg {
		if err := m.client.SetConfig(context.Background(), types.ReasoningEffortConfigKey, e); err != nil {
			return errMsg{err}
		}
		return infoMsg{"reasoning effort: " + e}
	}
}
