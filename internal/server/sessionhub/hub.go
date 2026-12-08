// Package sessionhub keeps chat sessions alive on the server independently of any
// client connection. Each active session is a goroutine that runs agent turns,
// buffers the in-flight turn's stream events (sequence-numbered) for resume, and
// fans them out to every connected WebSocket subscriber. A session goroutine
// outlives client disconnects and exits only after an idle period with no
// connection and no running turn — so a user can submit a prompt, disconnect, and
// reconnect later to see the result and continue.
package sessionhub

import (
	"context"
	"strconv"
	"sync"
	"time"

	"github.com/ivoras/harlequin/internal/server/sessionlog"
	"github.com/ivoras/harlequin/internal/shared/types"
)

// Agent is the subset of the server agent the hub drives. It is an interface so
// the hub does not pull in the storage/sqlite-vec link chain (keeping it
// unit-testable); the concrete agent is adapted to it in main.
type Agent interface {
	// Run executes one turn, streaming events to emit. The context is the
	// session's (not a request's), so it survives client disconnects.
	Run(ctx context.Context, projectID, sessionID, userID int64, username, role, api, iface, content, effort string, emit func(types.StreamEvent)) error
	// LastMessageID returns the highest committed message id in the session: the
	// watermark between durable history and the in-flight turn's replay buffer.
	LastMessageID(ctx context.Context, projectID, userID, sessionID int64) (int64, error)
}

// subEventBuffer is the per-subscriber send queue depth. Token events are
// frequent; a slow consumer that overflows it is dropped (its channel closed) so
// the client reconnects and cold-resumes rather than back-pressuring the turn.
const subEventBuffer = 1024

// promptQueueDepth bounds prompts queued for a single session while a turn runs.
const promptQueueDepth = 64

// Hub owns the live session goroutines, keyed by (userID, sessionID).
type Hub struct {
	agent Agent
	log   *sessionlog.Logger
	idle  time.Duration

	baseCtx context.Context
	cancel  context.CancelFunc

	mu       sync.Mutex
	sessions map[string]*liveSession
}

// New constructs a Hub. idle is how long a session may sit with no connection and
// no running turn before its goroutine exits (defaults to 30m if non-positive).
func New(ag Agent, log *sessionlog.Logger, idle time.Duration) *Hub {
	if idle <= 0 {
		idle = 30 * time.Minute
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Hub{
		agent:    ag,
		log:      log,
		idle:     idle,
		baseCtx:  ctx,
		cancel:   cancel,
		sessions: map[string]*liveSession{},
	}
}

// Stop signals all session goroutines to exit (best-effort; in-flight turns end).
func (h *Hub) Stop() { h.cancel() }

// closeWait bounds how long CloseProject waits for an interrupted turn to wind
// down before the caller deletes the project's data underneath it.
const closeWait = 15 * time.Second

// CloseProject tears down every live session of a deleted project: in-flight
// turns are cancelled, connected clients are disconnected, and the goroutines
// exit. It waits (bounded) for them so no turn is still writing to the project
// database when its files are removed.
func (h *Hub) CloseProject(projectID int64) {
	var victims []*liveSession
	h.mu.Lock()
	for k, ls := range h.sessions {
		if ls.projectID == projectID {
			victims = append(victims, ls)
			delete(h.sessions, k)
		}
	}
	h.mu.Unlock()
	deadline := time.After(closeWait)
	for _, ls := range victims {
		close(ls.done)
		ls.mu.Lock()
		for sub := range ls.subs {
			close(sub.ch)
			delete(ls.subs, sub)
		}
		cancel := ls.turnCancel
		ls.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		select {
		case <-ls.exited:
		case <-deadline:
		}
	}
}

// sessionKey identifies a live session. Project sessions are keyed by project id
// (shared across all members → one live session); personal sessions by user id.
func sessionKey(projectID, userID, sessID int64) string {
	if projectID > 0 {
		return "p" + strconv.FormatInt(projectID, 10) + "/" + strconv.FormatInt(sessID, 10)
	}
	return "u" + strconv.FormatInt(userID, 10) + "/" + strconv.FormatInt(sessID, 10)
}

// Attach registers a new connection to the user's session, spawning the session
// goroutine if needed, and returns a Subscription the WebSocket handler drives.
// user provides identity (id/email/role); sess provides the medium/transport and
// session id. The returned Subscription must be Closed when the connection ends.
// projectID is 0 for a personal session, or the owning project for a shared
// project session (members share one live session, keyed by project+session).
func (h *Hub) Attach(user *types.User, projectID int64, sess *types.Session) *Subscription {
	k := sessionKey(projectID, user.ID, sess.ID)
	h.mu.Lock()
	ls := h.sessions[k]
	if ls == nil {
		ls = &liveSession{
			hub:       h,
			key:       k,
			projectID: projectID,
			userID:    user.ID,
			sessID:    sess.ID,
			api:       sess.API,
			iface:     sess.Interface,
			prompts:   make(chan prompt, promptQueueDepth),
			activity:  make(chan struct{}, 1),
			subs:      map[*subscriber]struct{}{},
			done:      make(chan struct{}),
			exited:    make(chan struct{}),
		}
		h.sessions[k] = ls
		go ls.loop()
	}
	ls.mu.Lock()
	ls.attached++
	delete(ls.revoked, user.ID) // callers attach only after a membership check
	ls.mu.Unlock()
	h.mu.Unlock()

	ls.signalActivity()
	return &Subscription{ls: ls, user: *user, sub: &subscriber{ch: make(chan types.StreamEvent, subEventBuffer), userID: user.ID}}
}

// LiveStats counts live sessions that have at least one connected client.
type LiveStats struct {
	Sessions    int `json:"sessions"`      // sessions with ≥1 connection
	Connections int `json:"connections"`   // open client connections to them
	Running     int `json:"running_turns"` // of those sessions, how many are running a turn
}

// Stats returns live connection counts; userID 0 = every user, otherwise only
// that user's own connections (and the sessions they're connected to).
func (h *Hub) Stats(userID int64) LiveStats {
	h.mu.Lock()
	all := make([]*liveSession, 0, len(h.sessions))
	for _, ls := range h.sessions {
		all = append(all, ls)
	}
	h.mu.Unlock()
	var st LiveStats
	for _, ls := range all {
		ls.mu.Lock()
		n := 0
		for sub := range ls.subs {
			if userID == 0 || sub.userID == userID {
				n++
			}
		}
		if n > 0 {
			st.Sessions++
			st.Connections += n
			if ls.running {
				st.Running++
			}
		}
		ls.mu.Unlock()
	}
	return st
}

// Busy reports whether the live session is running a turn or has prompts
// queued (a session with no live goroutine is idle).
func (h *Hub) Busy(projectID, userID, sessID int64) bool {
	h.mu.Lock()
	ls := h.sessions[sessionKey(projectID, userID, sessID)]
	h.mu.Unlock()
	if ls == nil {
		return false
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	return ls.running || len(ls.prompts) > 0
}

// DropUser cuts a member who was removed from a project off its live sessions:
// their connections are closed (clients reconnect and fail the membership
// check), their queued prompts are dropped, and a turn they are running is
// interrupted. Other members are unaffected.
func (h *Hub) DropUser(projectID, userID int64) {
	h.mu.Lock()
	var hit []*liveSession
	for _, ls := range h.sessions {
		if ls.projectID == projectID {
			hit = append(hit, ls)
		}
	}
	h.mu.Unlock()
	for _, ls := range hit {
		ls.mu.Lock()
		if ls.revoked == nil {
			ls.revoked = map[int64]bool{}
		}
		ls.revoked[userID] = true
		for sub := range ls.subs {
			if sub.userID == userID {
				close(sub.ch)
				delete(ls.subs, sub)
			}
		}
		var cancel context.CancelFunc
		if ls.running && ls.turnUser == userID {
			cancel = ls.turnCancel
		}
		ls.mu.Unlock()
		if cancel != nil {
			cancel()
		}
	}
}

// subscriber is one connected client's live event queue.
type subscriber struct {
	ch     chan types.StreamEvent
	userID int64
}

// liveSession is one session's long-lived goroutine and shared state.
type liveSession struct {
	hub       *Hub
	key       string
	projectID int64
	userID    int64 // whose db holds a personal session's history (the first attacher)
	sessID    int64
	api       string
	iface     string

	prompts  chan prompt
	activity chan struct{}
	done     chan struct{} // closed by CloseProject: the loop must exit
	exited   chan struct{} // closed when loop returns

	mu       sync.Mutex
	subs     map[*subscriber]struct{} // receive live events (added on resume)
	attached int                      // connections present (for idle liveness)
	buf      []types.StreamEvent      // current turn's events (seq-ordered)
	seq      int                      // session-monotonic event sequence
	running  bool
	// committedThrough is the highest message id durable before the in-flight
	// turn began: the cut between history (load from DB) and the live buffer.
	committedThrough int64
	turnCancel       context.CancelFunc
	turnSawErr       bool  // an SSEError was emitted this turn (so the hub need not add one)
	turnUser         int64 // who is running the in-flight turn
	// revoked holds members removed from the project (DropUser): their queued
	// prompts are dropped. Cleared when they attach again (after re-joining).
	revoked map[int64]bool
}

// prompt is one queued message and the member who sent it. In a shared project
// session the turn runs as the sender — their role, personal data, skills and
// MCP credentials — never as whoever happened to open the session first.
type prompt struct {
	content string
	effort  string // reasoning effort picked for this prompt ("" = the sender's saved choice)
	user    types.User
}

// loop runs the session: it serializes prompts (one turn at a time) and reaps the
// session after an idle period with no connection and no running turn.
func (ls *liveSession) loop() {
	defer close(ls.exited)
	idle := time.NewTimer(ls.hub.idle)
	defer idle.Stop()
	for {
		select {
		case <-ls.done:
			return

		case p := <-ls.prompts:
			select {
			case <-ls.done: // closed while this prompt was queued: drop it
				return
			default:
			}
			ls.mu.Lock()
			revoked := ls.revoked[p.user.ID]
			ls.mu.Unlock()
			if revoked { // sender was removed from the project while queued
				continue
			}
			stopTimer(idle)
			ls.runTurn(p)
			idle.Reset(ls.hub.idle)

		case <-ls.activity:
			stopTimer(idle)
			idle.Reset(ls.hub.idle)

		case <-idle.C:
			// Expire only with no connection and no running turn. Decide under both
			// locks so a concurrent Attach either keeps the session (sees us not yet
			// removed) or creates a fresh one (after removal) — never attaches to a
			// session about to exit.
			ls.hub.mu.Lock()
			ls.mu.Lock()
			expire := ls.attached == 0 && !ls.running
			if expire {
				delete(ls.hub.sessions, ls.key)
			}
			ls.mu.Unlock()
			ls.hub.mu.Unlock()
			if expire {
				ls.log(sessionlog.TypeSessionExpired, map[string]any{"idle": ls.hub.idle.String()})
				return
			}
			idle.Reset(ls.hub.idle)

		case <-ls.hub.baseCtx.Done():
			return
		}
	}
}

func stopTimer(t *time.Timer) {
	if !t.Stop() {
		select {
		case <-t.C:
		default:
		}
	}
}

// runTurn runs one agent turn under a session-scoped (interruptible) context. A
// client disconnect does not cancel it; only an explicit interrupt or hub stop
// does.
func (ls *liveSession) runTurn(p prompt) {
	// Capture the durable-history watermark before the turn writes its first
	// (user) message.
	startID, _ := ls.hub.agent.LastMessageID(ls.hub.baseCtx, ls.projectID, ls.userID, ls.sessID)

	turnCtx, cancel := context.WithCancel(ls.hub.baseCtx)
	ls.mu.Lock()
	ls.buf = nil // fresh buffer; seq keeps incrementing across turns
	ls.turnSawErr = false
	ls.running = true
	ls.committedThrough = startID
	ls.turnCancel = cancel
	ls.turnUser = p.user.ID
	ls.mu.Unlock()

	err := ls.hub.agent.Run(turnCtx, ls.projectID, ls.sessID, p.user.ID, p.user.Email, p.user.Role, ls.api, ls.iface, p.content, p.effort, ls.emit)

	ls.mu.Lock()
	ls.running = false
	ls.turnCancel = nil
	sawErr := ls.turnSawErr
	ls.mu.Unlock()
	cancel()

	// Surface a hard error not already streamed by the loop (skip interrupts).
	if err != nil && turnCtx.Err() == nil && !sawErr {
		ls.emit(types.StreamEvent{Type: types.SSEError, Error: err.Error()})
	}
	// Run emits SSEDone only on success, but clients end the turn only on
	// SSEDone — without one after a failed (or interrupted) turn they keep the
	// spinner up and queue every subsequent prompt against a session that is
	// actually free.
	if err != nil {
		ls.emit(types.StreamEvent{Type: types.SSEDone})
	}
}

// emit assigns a sequence number, appends to the turn buffer, and fans the event
// out to live subscribers. A subscriber whose queue is full is dropped (channel
// closed) so its WebSocket writer ends and the client reconnects/cold-resumes.
func (ls *liveSession) emit(ev types.StreamEvent) {
	ls.mu.Lock()
	ls.seq++
	ev.Seq = ls.seq
	ls.buf = append(ls.buf, ev)
	if ev.Type == types.SSEError {
		ls.turnSawErr = true
	}
	for sub := range ls.subs {
		select {
		case sub.ch <- ev:
		default:
			close(sub.ch)
			delete(ls.subs, sub)
		}
	}
	ls.mu.Unlock()
}

func (ls *liveSession) signalActivity() {
	select {
	case ls.activity <- struct{}{}:
	default:
	}
}

// submit queues a prompt for the session loop (runs after any in-flight turn).
func (ls *liveSession) submit(p prompt) {
	select {
	case ls.prompts <- p:
	default:
		// Queue full: report rather than block the connection's reader.
		ls.emit(types.StreamEvent{Type: types.SSEError, Error: "session prompt queue full"})
	}
}

// interrupt cancels the in-flight turn (if any) without ending the session.
func (ls *liveSession) interrupt() {
	ls.mu.Lock()
	cancel := ls.turnCancel
	ls.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// resume registers sub for live events and returns the synced control frame plus
// the replay slice the caller must send before pumping live events. Done under
// one lock so no event falls between the buffer snapshot and going live.
func (ls *liveSession) resume(sub *subscriber, haveSeq int) (types.StreamEvent, []types.StreamEvent) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	synced := types.StreamEvent{
		Type:             types.SSESynced,
		Running:          ls.running,
		CommittedThrough: ls.committedThrough,
		Seq:              ls.seq,
	}
	var replay []types.StreamEvent
	switch {
	case ls.running || haveSeq > 0:
		// An in-flight turn, or a warm client that dropped mid-turn and came back
		// after it ended: it must still receive what it missed (tool results, the
		// error, the final done) or its transcript is stuck at the last thing it saw.
		for _, ev := range ls.buf {
			if ev.Seq > haveSeq {
				replay = append(replay, ev)
			}
		}
	default:
		// Cold resume after a finished turn: the committed history the client
		// loads already holds the turn's messages and, for a failed turn, its
		// stored error message — nothing to replay.
	}
	ls.subs[sub] = struct{}{}
	return synced, replay
}

func (ls *liveSession) detach(sub *subscriber) {
	ls.mu.Lock()
	if _, ok := ls.subs[sub]; ok {
		delete(ls.subs, sub)
		close(sub.ch)
	}
	if ls.attached > 0 {
		ls.attached--
	}
	ls.mu.Unlock()
	ls.signalActivity()
}

func (ls *liveSession) log(typ string, data map[string]any) {
	if ls.hub.log == nil {
		return
	}
	ls.hub.log.Log(ls.hub.baseCtx, sessionlog.Event{
		SessionID: ls.sessID,
		UserID:    ls.userID,
		Type:      typ,
		Data:      data,
	})
}

// Subscription is the WebSocket handler's handle to a live session.
type Subscription struct {
	ls   *liveSession
	sub  *subscriber
	user types.User // the connection's user: prompts it submits run as them
}

// Events is the channel of live events for this connection, valid after Resume.
func (s *Subscription) Events() <-chan types.StreamEvent { return s.sub.ch }

// Resume registers this connection for live events and returns the synced control
// frame plus the buffered events the caller must send (in order) before pumping
// Events(). haveSeq is the client's last processed Seq (0 = cold resume).
func (s *Subscription) Resume(haveSeq int) (types.StreamEvent, []types.StreamEvent) {
	cold := haveSeq == 0
	s.ls.log(sessionlog.TypeSessionResumed, map[string]any{"have_seq": haveSeq, "cold": cold})
	return s.ls.resume(s.sub, haveSeq)
}

// Submit queues a prompt for the session, with the reasoning effort picked for
// it ("" = the sender's saved choice).
func (s *Subscription) Submit(content, effort string) {
	s.ls.submit(prompt{content: content, effort: effort, user: s.user})
}

// Interrupt cancels the in-flight turn without ending the session.
func (s *Subscription) Interrupt() { s.ls.interrupt() }

// Close detaches this connection from the session.
func (s *Subscription) Close() { s.ls.detach(s.sub) }
