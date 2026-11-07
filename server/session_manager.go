package server

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/pkg/errors"

	"github.com/sorenisanerd/gotty/pkg/auth"
)

// SessionID uniquely identifies a server-side terminal session (UUID v4).
type SessionID string

const (
	// MaxSessionsPerUser bounds the number of concurrent sessions a single user can create.
	MaxSessionsPerUser = 16
	// MaxClientBufferSize bounds the unread byte buffer of an individual slow WebSocket client (4MB).
	MaxClientBufferSize = 4 * 1024 * 1024
)

// SessionInfo is the JSON representation of an active session for the REST API.
type SessionInfo struct {
	ID              SessionID `json:"id"`
	Name            string    `json:"name"`
	Username        string    `json:"username"`
	Mode            string    `json:"mode"`
	IsHostAccess    bool      `json:"is_host_access"`
	AttachedClients int       `json:"attached_clients"`
	CreatedAt       time.Time `json:"created_at"`
	LastDetachedAt  time.Time `json:"last_detached_at,omitempty"`
}

// Session represents a persistent server-side PTY/Container session with a circular replay buffer.
type Session struct {
	ID              SessionID                        `json:"id"`
	Name            string                           `json:"name"`
	Username        string                           `json:"username"`
	Mode            string                           `json:"mode"`
	UID             uint32                           `json:"uid"`
	GID             uint32                           `json:"gid"`
	HomeDir         string                           `json:"home_dir"`
	IsHostAccess    bool                             `json:"is_host_access"`
	ContainerID     string                           `json:"container_id"`
	PTYMaster       Slave                            `json:"-"`
	RingBuffer      *CircularBuffer                  `json:"-"`
	AttachedClients map[*sessionClientSlave]struct{} `json:"-"`
	WSMutex         sync.RWMutex                     `json:"-"`
	ReapTimer       *time.Timer                      `json:"-"`
	ReapDuration    time.Duration                    `json:"-"`
	CreatedAt       time.Time                        `json:"created_at"`
	LastDetachedAt  time.Time                        `json:"last_detached_at"`
	closed          bool
	onReap          func(SessionID)
	oscStripper     oscRingStripper
}

// oscRingStripper filters transient OSC 7777 (godl download), OSC 52 (clipboard write),
// and terminal capability/color query sequences (DA1/DA2/DA3, DSR, DECRQM, XTVERSION,
// DCS queries, and OSC 4/10/11/12;? color queries) out of the 1MB reconnect RingBuffer.
// This ensures page reloads and session re-attachments do not re-trigger downloads or cause
// xterm.js to emit delayed query responses (e.g. "62;4;9;22c2026;2$y...11;rgb:...") onto
// the user's shell prompt, while live attached clients still receive all sequences in real time.
type oscRingStripper struct {
	state    int
	escInSeq bool
	seq      []byte
}

const (
	stripStateNormal = iota
	stripStateEsc
	stripStateOSC
	stripStateOSCSuppress
	stripStateCSI
	stripStateDCS
)

var (
	osc7777Prefix = []byte("\x1b]7777;")
	osc52Prefix   = []byte("\x1b]52;")
)

func isCSIQuery(seq []byte) bool {
	// seq starts with "\x1b[" and ends with the CSI final byte (0x40..0x7E)
	if len(seq) < 3 {
		return false
	}
	final := seq[len(seq)-1]
	body := seq[2 : len(seq)-1]

	switch final {
	case 'c':
		// DA1 (\x1b[c, \x1b[0c), DA2 (\x1b[>c, \x1b[>0c), DA3 (\x1b[=c, \x1b[=0c)
		return true
	case 'n':
		// DSR / CPR (\x1b[5n, \x1b[6n, \x1b[?6n, \x1b[?15n, etc.)
		return true
	case 'p':
		// DECRQM (\x1b[?2026$p, \x1b[4$p, etc.) ends with "$p"
		return len(body) >= 1 && body[len(body)-1] == '$'
	case 'q':
		// XTVERSION (\x1b[>q, \x1b[>0q) or DECSCL/etc. Only strip '>' queries.
		return len(body) >= 1 && body[0] == '>'
	case 'u':
		// Kitty keyboard protocol query (\x1b[?u)
		return bytes.Equal(body, []byte("?"))
	case 'm':
		// XTQMODKEYS (\x1b[?4m)
		return len(body) >= 1 && body[0] == '?'
	case 'S':
		// XTSMGRAPHICS Sixel/ReGIS geometry query (\x1b[?2;1;0S)
		return len(body) >= 1 && body[0] == '?'
	case 't':
		// XTWINOPS window report queries (\x1b[14t, \x1b[16t, \x1b[18t, etc.)
		if len(body) == 2 && body[0] == '1' && (body[1] == '1' || body[1] == '3' || body[1] == '4' || body[1] == '5' || body[1] == '6' || body[1] == '8' || body[1] == '9') {
			return true
		}
	}
	return false
}

func isOSCQuery(seq []byte) bool {
	// seq starts with "\x1b]" and includes the terminator (\x07 or \x1b\\)
	payload := seq[2:]
	if len(payload) > 0 && payload[len(payload)-1] == 0x07 {
		payload = payload[:len(payload)-1]
	} else if len(payload) >= 2 && payload[len(payload)-2] == 0x1b && payload[len(payload)-1] == '\\' {
		payload = payload[:len(payload)-2]
	}
	// Strip any OSC inquiry containing ";?" (e.g. \x1b]10;?\x07, \x1b]11;?\x1b\\, \x1b]4;0;?\x07)
	return bytes.HasSuffix(payload, []byte(";?")) || bytes.Contains(payload, []byte(";?;"))
}

func isDCSQuery(seq []byte) bool {
	// seq starts with "\x1bP" and ends with ST (\x1b\\) or BEL (\x07)
	// Strip DECRQSS (\x1bP$q...\x1b\\) and XTGETTCAP (\x1bP+q...\x1b\\)
	return bytes.HasPrefix(seq, []byte("\x1bP$q")) || bytes.HasPrefix(seq, []byte("\x1bP+q"))
}

func (o *oscRingStripper) Filter(chunk []byte) []byte {
	var out []byte
	for _, b := range chunk {
		switch o.state {
		case stripStateNormal:
			if b == 0x1b {
				o.seq = append(o.seq[:0], b)
				o.state = stripStateEsc
			} else {
				out = append(out, b)
			}

		case stripStateEsc:
			o.seq = append(o.seq, b)
			switch b {
			case ']':
				o.state = stripStateOSC
				o.escInSeq = false
			case '[':
				o.state = stripStateCSI
			case 'P':
				o.state = stripStateDCS
				o.escInSeq = false
			case 0x1b:
				// Consecutive ESC: flush previous ESC and stay in stripStateEsc
				out = append(out, 0x1b)
				o.seq = append(o.seq[:0], 0x1b)
			default:
				out = append(out, o.seq...)
				o.seq = o.seq[:0]
				o.state = stripStateNormal
			}

		case stripStateCSI:
			if b == 0x1b {
				// Interrupted CSI sequence: flush accumulated bytes and restart at ESC
				out = append(out, o.seq...)
				o.seq = append(o.seq[:0], 0x1b)
				o.state = stripStateEsc
				continue
			}
			o.seq = append(o.seq, b)
			if b >= 0x40 && b <= 0x7e {
				if !isCSIQuery(o.seq) {
					out = append(out, o.seq...)
				}
				o.seq = o.seq[:0]
				o.state = stripStateNormal
			} else if len(o.seq) > 64 {
				out = append(out, o.seq...)
				o.seq = o.seq[:0]
				o.state = stripStateNormal
			}

		case stripStateOSC:
			o.seq = append(o.seq, b)
			if bytes.Equal(o.seq, osc7777Prefix) || bytes.Equal(o.seq, osc52Prefix) {
				o.seq = o.seq[:0]
				o.state = stripStateOSCSuppress
				o.escInSeq = false
				continue
			}
			if o.escInSeq {
				o.escInSeq = false
				if b == '\\' {
					if !isOSCQuery(o.seq) {
						out = append(out, o.seq...)
					}
					o.seq = o.seq[:0]
					o.state = stripStateNormal
					continue
				} else if b == 0x1b {
					o.escInSeq = true
				}
			} else if b == 0x07 {
				if !isOSCQuery(o.seq) {
					out = append(out, o.seq...)
				}
				o.seq = o.seq[:0]
				o.state = stripStateNormal
				continue
			} else if b == 0x1b {
				o.escInSeq = true
			}
			if len(o.seq) > 256 {
				// Long non-52/7777 OSC (e.g. window title or hyperlink): flush and pass through rest
				out = append(out, o.seq...)
				o.seq = o.seq[:0]
				o.state = stripStateNormal
			}

		case stripStateOSCSuppress:
			if o.escInSeq {
				o.escInSeq = false
				if b == '\\' {
					o.state = stripStateNormal
				} else if b == 0x1b {
					o.escInSeq = true
				}
				continue
			}
			if b == 0x07 {
				o.state = stripStateNormal
			} else if b == 0x1b {
				o.escInSeq = true
			}

		case stripStateDCS:
			o.seq = append(o.seq, b)
			if o.escInSeq {
				o.escInSeq = false
				if b == '\\' {
					if !isDCSQuery(o.seq) {
						out = append(out, o.seq...)
					}
					o.seq = o.seq[:0]
					o.state = stripStateNormal
					continue
				} else if b == 0x1b {
					o.escInSeq = true
				}
			} else if b == 0x07 {
				if !isDCSQuery(o.seq) {
					out = append(out, o.seq...)
				}
				o.seq = o.seq[:0]
				o.state = stripStateNormal
				continue
			} else if b == 0x1b {
				o.escInSeq = true
			}
			if len(o.seq) > 256 && !isDCSQuery(o.seq) {
				// Non-query DCS (e.g. Sixel image data \x1bPq...): flush and pass through rest
				out = append(out, o.seq...)
				o.seq = o.seq[:0]
				o.state = stripStateNormal
			}
		}
	}
	return out
}

// SessionSpawner is a function that creates a new Slave for a given user, session ID, and mode.
type SessionSpawner func(user *auth.UserIdentity, sessionID SessionID, mode string) (Slave, error)

// SessionManager manages persistent user sessions, ring buffers, and reap timers.
type SessionManager struct {
	mu             sync.RWMutex
	sessions       map[SessionID]*Session
	spawner        SessionSpawner
	ringBufferSize int
}

// NewSessionManager creates a new SessionManager.
func NewSessionManager(spawner SessionSpawner) *SessionManager {
	return &SessionManager{
		sessions:       make(map[SessionID]*Session),
		spawner:        spawner,
		ringBufferSize: DefaultRingBufferSize,
	}
}

// generateUUIDv4 returns a random RFC 4122 UUID v4 string.
func generateUUIDv4() SessionID {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return SessionID(fmt.Sprintf("%s-%s-%s-%s-%s",
		hex.EncodeToString(b[0:4]),
		hex.EncodeToString(b[4:6]),
		hex.EncodeToString(b[6:8]),
		hex.EncodeToString(b[8:10]),
		hex.EncodeToString(b[10:16]),
	))
}

// CreateSession spawns a new PTY/Container session for the authenticated user.
func (sm *SessionManager) CreateSession(user *auth.UserIdentity, name string, mode string, reapDuration time.Duration) (*Session, error) {
	if user == nil {
		return nil, errors.New("session_manager: user identity is required")
	}

	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		if user.IsHostAccess {
			mode = "host"
		} else {
			mode = "sandbox"
		}
	}
	// Normalize any privileged requests: privileged container mode is removed
	if mode == "privileged" || mode == "privileged_container" {
		if user.IsHostAccess {
			mode = "host"
		} else {
			mode = "sandbox"
		}
	}
	if !user.IsHostAccess && mode == "host" {
		mode = "sandbox"
	}

	existingSessions := sm.ListSessions(user.Username)
	if len(existingSessions) >= MaxSessionsPerUser {
		return nil, fmt.Errorf("session limit reached (%d active sessions maximum per user)", MaxSessionsPerUser)
	}

	id := generateUUIDv4()
	slave, err := sm.spawner(user, id, mode)
	if err != nil {
		return nil, errors.Wrap(err, "failed to spawn session backend")
	}

	if name == "" {
		count := len(existingSessions) + 1
		name = fmt.Sprintf("Session %d", count)
	}

	sess := &Session{
		ID:              id,
		Name:            name,
		Username:        user.Username,
		Mode:            mode,
		UID:             user.UID,
		GID:             user.GID,
		HomeDir:         user.HomeDir,
		IsHostAccess:    user.IsHostAccess,
		ContainerID:     fmt.Sprintf("gotty-%s-%s", user.Username, id),
		PTYMaster:       slave,
		RingBuffer:      NewCircularBuffer(sm.ringBufferSize),
		AttachedClients: make(map[*sessionClientSlave]struct{}),
		ReapDuration:    reapDuration,
		CreatedAt:       time.Now(),
		LastDetachedAt:  time.Now(),
		onReap: func(sid SessionID) {
			sm.mu.Lock()
			delete(sm.sessions, sid)
			sm.mu.Unlock()
		},
	}

	sm.mu.Lock()
	sm.sessions[id] = sess
	sm.mu.Unlock()

	// Start background reader from PTYMaster
	go sess.readLoop()

	// Start initial reap timer until first client attaches
	sess.WSMutex.Lock()
	sess.armReapTimerLocked()
	sess.WSMutex.Unlock()

	return sess, nil
}

// GetSession retrieves a session owned by username.
func (sm *SessionManager) GetSession(id SessionID, username string) (*Session, error) {
	sm.mu.RLock()
	sess, ok := sm.sessions[id]
	sm.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("session %s not found", id)
	}
	if username != "" && sess.Username != username {
		return nil, fmt.Errorf("session %s does not belong to user %s", id, username)
	}
	return sess, nil
}

// ListSessions returns all active sessions for the given username.
func (sm *SessionManager) ListSessions(username string) []SessionInfo {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	var list []SessionInfo
	for _, s := range sm.sessions {
		if username != "" && s.Username != username {
			continue
		}
		s.WSMutex.RLock()
		info := SessionInfo{
			ID:              s.ID,
			Name:            s.Name,
			Username:        s.Username,
			Mode:            s.Mode,
			IsHostAccess:    s.IsHostAccess,
			AttachedClients: len(s.AttachedClients),
			CreatedAt:       s.CreatedAt,
			LastDetachedAt:  s.LastDetachedAt,
		}
		s.WSMutex.RUnlock()
		list = append(list, info)
	}
	return list
}

// RenameSession updates the human-readable tab title of a session.
func (sm *SessionManager) RenameSession(id SessionID, username string, newName string) error {
	sess, err := sm.GetSession(id, username)
	if err != nil {
		return err
	}
	sess.WSMutex.Lock()
	sess.Name = newName
	sess.WSMutex.Unlock()
	return nil
}

// UpdateUserReapDuration updates the reap policy for all active sessions belonging to username.
func (sm *SessionManager) UpdateUserReapDuration(username string, d time.Duration) {
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	for _, s := range sm.sessions {
		if s.Username == username {
			s.WSMutex.Lock()
			s.ReapDuration = d
			if len(s.AttachedClients) == 0 && !s.closed {
				s.armReapTimerLocked()
			}
			s.WSMutex.Unlock()
		}
	}
}

// DeleteSession terminates a session and removes it from the registry.
func (sm *SessionManager) DeleteSession(id SessionID, username string) error {
	sess, err := sm.GetSession(id, username)
	if err != nil {
		return err
	}
	sess.Terminate()
	return nil
}

// CloseAll terminates all active sessions managed by the SessionManager during server shutdown.
func (sm *SessionManager) CloseAll() {
	sm.mu.RLock()
	all := make([]*Session, 0, len(sm.sessions))
	for _, s := range sm.sessions {
		all = append(all, s)
	}
	sm.mu.RUnlock()

	for _, s := range all {
		s.Terminate()
	}
}

// ResolveSandboxContainerPID finds an active sandboxed container session for username
// and returns its container PID on the host (if any) and whether the user has an active container session.
func (sm *SessionManager) ResolveSandboxContainerPID(username string) (int, bool) {
	sm.mu.RLock()
	var candidates []*Session
	for _, s := range sm.sessions {
		if username == "" || s.Username == username {
			candidates = append(candidates, s)
		}
	}
	sm.mu.RUnlock()

	hasContainer := false
	for _, s := range candidates {
		if resolver, ok := s.PTYMaster.(ContainerPIDResolver); ok && resolver.IsSandboxedContainer() {
			hasContainer = true
			if pid, err := resolver.ResolveContainerPID(); err == nil && pid > 0 {
				return pid, true
			}
		}
	}
	return 0, hasContainer
}

// Attach connects a new virtual Slave client to the session, replaying the circular buffer.
func (sm *SessionManager) Attach(id SessionID, username string) (Slave, error) {
	sess, err := sm.GetSession(id, username)
	if err != nil {
		return nil, err
	}
	return sess.Attach(), nil
}

// Attach registers a new client to the session, replays RingBuffer, and cancels any reap timer.
func (s *Session) Attach() Slave {
	client := &sessionClientSlave{
		session: s,
	}
	client.cond = sync.NewCond(&client.mu)

	s.WSMutex.Lock()
	defer s.WSMutex.Unlock()

	if s.ReapTimer != nil {
		s.ReapTimer.Stop()
		s.ReapTimer = nil
	}

	// Seed client buffer with RingBuffer replay snapshot while holding WSMutex
	replay := s.RingBuffer.Bytes()
	if len(replay) > 0 {
		client.buf.Write(replay)
	}

	if s.closed {
		client.closed = true
	} else {
		s.AttachedClients[client] = struct{}{}
	}

	return client
}

func (s *Session) detach(client *sessionClientSlave) {
	s.WSMutex.Lock()
	defer s.WSMutex.Unlock()

	if _, exists := s.AttachedClients[client]; !exists {
		return
	}
	delete(s.AttachedClients, client)
	s.LastDetachedAt = time.Now()

	if len(s.AttachedClients) == 0 && !s.closed {
		s.armReapTimerLocked()
	}
}

func (s *Session) armReapTimerLocked() {
	if s.ReapTimer != nil {
		s.ReapTimer.Stop()
		s.ReapTimer = nil
	}
	if s.ReapDuration <= 0 {
		return
	}
	s.ReapTimer = time.AfterFunc(s.ReapDuration, func() {
		s.Terminate()
	})
}

// Terminate closes the underlying PTY/Container, disconnects all attached clients, and removes the session.
func (s *Session) Terminate() {
	s.WSMutex.Lock()
	if s.closed {
		s.WSMutex.Unlock()
		return
	}
	s.closed = true
	if s.ReapTimer != nil {
		s.ReapTimer.Stop()
		s.ReapTimer = nil
	}
	clients := make([]*sessionClientSlave, 0, len(s.AttachedClients))
	for c := range s.AttachedClients {
		clients = append(clients, c)
	}
	s.AttachedClients = make(map[*sessionClientSlave]struct{})
	s.WSMutex.Unlock()

	for _, c := range clients {
		c.closeInternal()
	}

	if s.PTYMaster != nil {
		_ = s.PTYMaster.Close()
	}
	s.RingBuffer.Reset()

	if s.onReap != nil {
		s.onReap(s.ID)
	}
}

func (s *Session) readLoop() {
	buf := make([]byte, 4096)
	for {
		n, err := s.PTYMaster.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			s.WSMutex.Lock()
			if filtered := s.oscStripper.Filter(chunk); len(filtered) > 0 {
				_, _ = s.RingBuffer.Write(filtered)
			}
			for c := range s.AttachedClients {
				c.push(chunk)
			}
			s.WSMutex.Unlock()
		}
		if err != nil {
			s.Terminate()
			return
		}
	}
}

// ResolveCWD resolves the active working directory of the session's shell process.
func (s *Session) ResolveCWD() (string, error) {
	if resolver, ok := s.PTYMaster.(CWDResolver); ok {
		if cwd, err := resolver.ResolveCWD(); err == nil && cwd != "" {
			return cwd, nil
		}
	}
	return "", errors.New("session slave does not support CWD resolution")
}

// sessionClientSlave adapts an attached WebSocket client to the server.Slave interface.
// Closing sessionClientSlave detaches the client without terminating the underlying Session.
type sessionClientSlave struct {
	session *Session
	mu      sync.Mutex
	cond    *sync.Cond
	buf     bytes.Buffer
	closed  bool
}

func (c *sessionClientSlave) push(data []byte) {
	c.mu.Lock()
	if !c.closed {
		if c.buf.Len()+len(data) > MaxClientBufferSize {
			// Drop oldest unread bytes so a slow client never causes unbounded OOM growth
			excess := (c.buf.Len() + len(data)) - MaxClientBufferSize
			if excess >= c.buf.Len() {
				c.buf.Reset()
				if len(data) > MaxClientBufferSize {
					data = data[len(data)-MaxClientBufferSize:]
				}
			} else {
				_ = c.buf.Next(excess)
			}
		}
		_, _ = c.buf.Write(data)
		c.cond.Signal()
	}
	c.mu.Unlock()
}

func (c *sessionClientSlave) closeInternal() {
	c.mu.Lock()
	if !c.closed {
		c.closed = true
		c.cond.Broadcast()
	}
	c.mu.Unlock()
}

func (c *sessionClientSlave) Read(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	for c.buf.Len() == 0 && !c.closed {
		c.cond.Wait()
	}
	if c.buf.Len() > 0 {
		return c.buf.Read(p)
	}
	return 0, io.EOF
}

func (c *sessionClientSlave) Write(p []byte) (int, error) {
	c.session.WSMutex.RLock()
	closed := c.session.closed
	s := c.session.PTYMaster
	c.session.WSMutex.RUnlock()
	if closed || s == nil {
		return 0, io.ErrClosedPipe
	}
	return s.Write(p)
}

// Close detaches this WebSocket client from the session while keeping the session alive.
func (c *sessionClientSlave) Close() error {
	c.closeInternal()
	c.session.detach(c)
	return nil
}

func (c *sessionClientSlave) WindowTitleVariables() map[string]interface{} {
	if c.session.PTYMaster != nil {
		vars := c.session.PTYMaster.WindowTitleVariables()
		if vars != nil {
			return vars
		}
	}
	return map[string]interface{}{
		"session_id": c.session.ID,
		"username":   c.session.Username,
	}
}

func (c *sessionClientSlave) ResizeTerminal(columns int, rows int) error {
	if c.session.PTYMaster != nil {
		return c.session.PTYMaster.ResizeTerminal(columns, rows)
	}
	return nil
}
