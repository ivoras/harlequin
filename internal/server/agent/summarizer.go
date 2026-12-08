package agent

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/ivoras/harlequin/internal/server/docevents"
	"github.com/ivoras/harlequin/internal/server/llm"
	"github.com/ivoras/harlequin/internal/shared/types"
)

const (
	// autoTitleInterval is how often the background titler scans for work.
	autoTitleInterval = time.Minute
	// interfaceAliveWindow is how recently an interface must have made a request
	// to be considered live (and thus worth notifying about a new title).
	interfaceAliveWindow = 3 * time.Minute
	// autoTitleMaxWords caps the generated title length.
	autoTitleMaxWords = 6
	// autoTitleMsgChars / autoTitleTotalChars bound the transcript sent to the LLM
	// (keeps the prompt small for slow local models).
	autoTitleMsgChars   = 400
	autoTitleTotalChars = 2000
)

// RunAutoTitle runs the background session auto-titler until ctx is cancelled:
// once a minute, whenever the default LLM is free (no live turn), it gives a short
// title to any generically-named session that has a user message. Blocks; run in
// a goroutine.
func (a *Agent) RunAutoTitle(ctx context.Context, enabled bool) {
	if !enabled {
		return
	}
	t := time.NewTicker(autoTitleInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.titlePass(ctx)
		}
	}
}

// llmFree reports whether no agent turn is currently using the LLM, so
// background jobs (titling, extraction — see RunBackgroundLLM) can borrow it
// without competing with a live turn.
func (a *Agent) llmFree() bool { return a.inFlight.Load() == 0 }

// titlePass titles eligible sessions for every user. The per-title LLM call is
// gated by RunBackgroundLLM; the llmFree checks here are just cheap early
// bails so the pass doesn't scan databases while a turn is running.
func (a *Agent) titlePass(ctx context.Context) {
	if !a.llmFree() {
		return
	}
	_ = a.Storage.EachUser(ctx, func(userID int64, udb *sql.DB) error {
		if !a.llmFree() {
			return context.Canceled // a turn started; resume next tick
		}
		sessions, err := a.Sessions.UntitledWithUserMessage(ctx, udb)
		if err != nil {
			return nil // skip this user on error
		}
		for _, c := range sessions {
			if !a.llmFree() {
				return context.Canceled
			}
			a.titleOne(ctx, udb, 0, userID, c.ID, c.Interface)
		}
		return nil
	})
	// Project sessions live in the project db, invisible to the per-user scan.
	_ = a.Storage.EachProject(ctx, func(projectID int64, pdb *sql.DB) error {
		sessions, err := a.Sessions.UntitledWithUserMessage(ctx, pdb)
		if err != nil {
			return nil
		}
		for _, c := range sessions {
			if !a.llmFree() {
				return context.Canceled
			}
			a.titleOne(ctx, pdb, projectID, 0, c.ID, c.Interface)
		}
		return nil
	})
}

// titleOne summarizes one session into a title, persists it, and notifies
// the client to refresh its header.
func (a *Agent) titleOne(ctx context.Context, udb *sql.DB, projectID, userID, sessID int64, iface string) {
	msgs, err := a.Sessions.Messages(ctx, udb, sessID)
	if err != nil || len(msgs) == 0 {
		return
	}
	// Bill the title to the session. A project session has no acting user here,
	// so it goes to its owner (the member who created it).
	payer := userID
	if projectID != 0 {
		_ = udb.QueryRowContext(ctx, `SELECT owner_user_id FROM sessions WHERE id = ?`, sessID).Scan(&payer)
	}
	if payer != 0 {
		ctx = llm.WithAttribution(ctx, llm.Attribution{UserID: payer, ProjectID: projectID, SessionID: sessID})
	}
	title, err := a.generateTitle(ctx, msgs)
	if err != nil || title == "" {
		return
	}
	if err := a.Sessions.SetTitle(ctx, udb, sessID, title); err != nil {
		log.Printf("auto-title: set title for sess %d (user %d): %v", sessID, userID, err)
		return
	}
	log.Printf("auto-title: sess %d (user %d, project %d) -> %q", sessID, userID, projectID, title)
	// Sidebars list titles; tell connected clients to re-list.
	if projectID != 0 {
		a.DocEvents.Publish(docevents.Event{Op: docevents.SessionTitled, Scope: "project", ProjectID: projectID})
	} else {
		a.DocEvents.Publish(docevents.Event{Op: docevents.SessionTitled, Scope: "personal", UserID: userID})
	}
	// Notify only the interface that owns this session, and only if it's live —
	// no point telling clients that aren't listening.
	// (userID 0 = project session: no single owner to notify; clients see it on refresh.)
	if userID != 0 && a.Notify != nil && a.Presence != nil && a.Presence.Alive(userID, iface, interfaceAliveWindow) {
		cid := sessID
		_, _ = a.Notify.Create(ctx, udb, types.Notification{
			Kind:      types.NotifyKindSessionTitle,
			Title:     title,
			SessionID: &cid,
			Interface: iface,
		})
	}
}

// generateTitle asks the default LLM for a terse title (<= autoTitleMaxWords).
func (a *Agent) generateTitle(ctx context.Context, msgs []types.Message) (string, error) {
	transcript := buildTranscript(msgs)
	if strings.TrimSpace(transcript) == "" {
		return "", nil
	}
	// The title follows the language the user writes in (not the documents'), so
	// a Croatian session gets a Croatian title and an English one an English title.
	const sys = "You write a terse title for a chat session. Write it in the language the User writes in (judge by the lines starting with \"User:\" only; ignore the language of the Assistant's text, quoted documents and file names). Reply with ONLY the title: at most 6 words, no surrounding quotes, no trailing punctuation, no preamble."
	// The completion shares the background-LLM slot with memory extraction: one
	// background job at a time, started only while no live turn is on the model,
	// preempted (and retried) if a live turn begins mid-completion.
	var text string
	var err error
	if !a.RunBackgroundLLM(ctx, func(jobCtx context.Context) {
		text, _, err = a.completeOnce(jobCtx, llm.ChatRequest{
			Model: a.BackgroundModel,
			Messages: []llm.Message{
				{Role: llm.RoleSystem, Content: sys},
				{Role: llm.RoleUser, Content: "Session:\n" + transcript + languageHint(msgs) + "\n\nTitle:"},
			},
			Temperature: new(0.2),
		})
	}) {
		return "", errors.New("no background LLM slot")
	}
	if err != nil {
		return "", err
	}
	return cleanTitle(text), nil
}

// languageHint lists the user's own messages right before the "Title:" cue. With
// the transcript alone, a model follows the language of a long assistant reply or
// quoted document over the user's (measured: wrong in about half of mixed cases;
// with this hint, 24 of 24 correct).
func languageHint(msgs []types.Message) string {
	var sb strings.Builder
	n := 0
	for _, m := range msgs {
		if m.Role != llm.RoleUser || strings.TrimSpace(m.Content) == "" || n == 3 {
			continue
		}
		fmt.Fprintf(&sb, "- %s\n", truncate(strings.TrimSpace(m.Content), 200))
		n++
	}
	if n == 0 {
		return ""
	}
	return "\n\nUser messages, for language only:\n" + sb.String() + "Write the title in the language of these user messages."
}

// buildTranscript renders the user/assistant turns into a compact, bounded text.
func buildTranscript(msgs []types.Message) string {
	var sb strings.Builder
	for _, m := range msgs {
		if m.Role != llm.RoleUser && m.Role != llm.RoleAssistant {
			continue
		}
		content := strings.TrimSpace(m.Content)
		if content == "" {
			continue
		}
		role := "User"
		if m.Role == llm.RoleAssistant {
			role = "Assistant"
		}
		fmt.Fprintf(&sb, "%s: %s\n", role, truncate(content, autoTitleMsgChars))
		if sb.Len() >= autoTitleTotalChars {
			break
		}
	}
	return sb.String()
}

// cleanTitle normalizes the model's reply into a short, plain title.
func cleanTitle(s string) string {
	s = strings.TrimSpace(s)
	// Drop a leading "Title:" the model may echo.
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i] // first line only
	}
	s = strings.TrimSpace(strings.TrimPrefix(s, "Title:"))
	s = strings.Trim(s, "\"'`")
	if fields := strings.Fields(s); len(fields) > autoTitleMaxWords {
		s = strings.Join(fields[:autoTitleMaxWords], " ")
	}
	s = strings.TrimRight(s, ".,;:!—-– ")
	return strings.TrimSpace(s)
}

func truncate(s string, max int) string {
	if len(s) > max {
		return s[:max] + "…"
	}
	return s
}
