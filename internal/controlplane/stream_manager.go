package controlplane

import (
	"errors"
	"sync"

	"github.com/google/uuid"
	"github.com/why-xn/kbridge/api/proto/connectorpb"
)

// Errors returned by Start.
var (
	ErrNoConnectorStream = errors.New("connector has no open stream")
	ErrTooManyStreams    = errors.New("too many concurrent streams")
)

// errConnectorDisconnected ends every session of a connector whose stream went away.
const errConnectorDisconnected = "connector disconnected"

// sessionOutputBuffer bounds how many chunks may queue for a slow client.
const sessionOutputBuffer = 64

// streamSender is the subset of the gRPC connector stream the manager needs to send on.
type streamSender interface {
	Send(*connectorpb.ControlPlaneStreamMessage) error
}

// StreamChunk is one piece of command output.
type StreamChunk struct {
	Type connectorpb.OutputType
	Data []byte
}

// PfKind tags a port-forward output chunk.
type PfKind int

const (
	PfKindData PfKind = iota
	PfKindClose
	PfKindConnError
	PfKindReady
	PfKindSessionError
)

// PfChunk is one port-forward message routed from the connector to the handler.
type PfChunk struct {
	Kind   PfKind
	ConnID uint32
	Data   []byte
	Err    string
}

// Session is a single streaming command in flight.
type Session struct {
	ID          string
	ConnectorID string
	Output      chan StreamChunk
	PfOutput    chan PfChunk // non-nil only for port-forward sessions
	done        chan struct{}
	once        sync.Once
	// exitCode and errMsg are written inside once.Do before closing done,
	// so reads after <-done are race-free without additional locking.
	exitCode int32
	errMsg   string
}

func (s *Session) close(exitCode int32, errMsg string) {
	s.once.Do(func() {
		s.exitCode = exitCode
		s.errMsg = errMsg
		if s.Output != nil {
			close(s.Output)
		}
		if s.PfOutput != nil {
			close(s.PfOutput)
		}
		close(s.done)
	})
}

// Wait blocks until the session ends and returns its exit code and error message.
func (s *Session) Wait() (int32, string) {
	<-s.done
	return s.exitCode, s.errMsg
}

type connectorConn struct {
	sender   streamSender
	mu       sync.Mutex // gRPC streams are not safe for concurrent Send
	sessions map[string]*Session
}

// SessionManager multiplexes streaming sessions over per-connector bidi streams.
type SessionManager struct {
	mu         sync.Mutex
	connectors map[string]*connectorConn
	sessions   map[string]*Session
	max        int
}

// NewSessionManager creates a manager allowing maxConcurrent sessions (<=0 means default 50).
func NewSessionManager(maxConcurrent int) *SessionManager {
	if maxConcurrent <= 0 {
		maxConcurrent = 50
	}
	return &SessionManager{
		connectors: make(map[string]*connectorConn),
		sessions:   make(map[string]*Session),
		max:        maxConcurrent,
	}
}

// RegisterConnectorStream records a connector's open stream.
func (m *SessionManager) RegisterConnectorStream(connectorID string, s streamSender) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.connectors[connectorID] = &connectorConn{sender: s, sessions: make(map[string]*Session)}
}

// HasConnectorStream reports whether the connector has an open stream.
func (m *SessionManager) HasConnectorStream(connectorID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.connectors[connectorID] != nil
}

// UnregisterConnectorStream drops a connector's stream s and closes all of its
// sessions. It does nothing and returns false when the connector has since opened
// another stream, so an old handler exiting cannot cut off the new one.
func (m *SessionManager) UnregisterConnectorStream(connectorID string, s streamSender) bool {
	return m.dropConnector(connectorID, func(conn *connectorConn) bool { return conn.sender == s })
}

// DropConnector removes a connector's stream, whichever it is, and closes all of its
// sessions, so a connector that was dropped or went silent serves none of them.
func (m *SessionManager) DropConnector(connectorID string) {
	m.dropConnector(connectorID, func(*connectorConn) bool { return true })
}

func (m *SessionManager) dropConnector(connectorID string, match func(*connectorConn) bool) bool {
	m.mu.Lock()
	conn := m.connectors[connectorID]
	if conn == nil || !match(conn) {
		m.mu.Unlock()
		return false
	}
	delete(m.connectors, connectorID)
	var dead []*Session
	for id, sess := range conn.sessions {
		dead = append(dead, sess)
		delete(m.sessions, id)
	}
	m.mu.Unlock()
	for _, sess := range dead {
		sess.close(-1, errConnectorDisconnected)
	}
	return true
}

// Start opens a non-interactive session (logs -f / get -w).
func (m *SessionManager) Start(connectorID, user string, command []string, namespace string) (*Session, error) {
	return m.startSession(connectorID, &connectorpb.StartStream{Command: command, Namespace: namespace, Identity: identityFor(user)})
}

// StartInteractive opens an interactive (tty) session and includes the initial size.
func (m *SessionManager) StartInteractive(connectorID, user string, command []string, namespace string, rows, cols uint16) (*Session, error) {
	return m.startSession(connectorID, &connectorpb.StartStream{
		Command: command, Namespace: namespace, Tty: true, Rows: uint32(rows), Cols: uint32(cols),
		Identity: identityFor(user),
	})
}

// StartWithStdin opens a stdin-streaming session without a TTY.
func (m *SessionManager) StartWithStdin(connectorID, user string, command []string, namespace string) (*Session, error) {
	return m.startSession(connectorID, &connectorpb.StartStream{
		Command: command, Namespace: namespace, Tty: false, Identity: identityFor(user),
	})
}

// startSession is the shared open path: send StartStream before inserting into
// the maps to close the phantom-session window (see prior comment).
func (m *SessionManager) startSession(connectorID string, start *connectorpb.StartStream) (*Session, error) {
	m.mu.Lock()
	conn := m.connectors[connectorID]
	if conn == nil {
		m.mu.Unlock()
		return nil, ErrNoConnectorStream
	}
	if len(m.sessions) >= m.max {
		m.mu.Unlock()
		return nil, ErrTooManyStreams
	}
	sess := &Session{
		ID:          uuid.New().String(),
		ConnectorID: connectorID,
		Output:      make(chan StreamChunk, sessionOutputBuffer),
		done:        make(chan struct{}),
	}
	m.mu.Unlock()

	// Send StartStream BEFORE inserting into the maps to close the phantom-session
	// window: a concurrent Cancel/Route must not observe a session the connector has
	// never received a StartStream for.  Inserting after a successful send is still
	// safe because the connector cannot produce StreamOutput until it receives
	// StartStream, spawns the kubectl process, and reads its first output — all of
	// which take far longer than the map insert that follows immediately after.
	start.SessionId = sess.ID
	if err := sendLocked(conn, &connectorpb.ControlPlaneStreamMessage{
		Msg: &connectorpb.ControlPlaneStreamMessage_Start{Start: start},
	}); err != nil {
		// Send failed: nothing was inserted, so there is nothing to clean up.
		return nil, err
	}

	m.mu.Lock()
	conn.sessions[sess.ID] = sess
	m.sessions[sess.ID] = sess
	m.mu.Unlock()
	return sess, nil
}

// SendStdin forwards stdin bytes to a session's connector.
func (m *SessionManager) SendStdin(sessionID string, data []byte) error {
	conn := m.connFor(sessionID)
	if conn == nil {
		return ErrNoConnectorStream
	}
	return sendLocked(conn, &connectorpb.ControlPlaneStreamMessage{Msg: &connectorpb.ControlPlaneStreamMessage_Stdin{
		Stdin: &connectorpb.StdinData{SessionId: sessionID, Data: data},
	}})
}

// CloseStdin tells a session's connector that the client's stdin reached EOF.
func (m *SessionManager) CloseStdin(sessionID string) error {
	conn := m.connFor(sessionID)
	if conn == nil {
		return ErrNoConnectorStream
	}
	return sendLocked(conn, &connectorpb.ControlPlaneStreamMessage{Msg: &connectorpb.ControlPlaneStreamMessage_Stdin{
		Stdin: &connectorpb.StdinData{SessionId: sessionID, Eof: true},
	}})
}

// SendResize forwards a window-size change to a session's connector.
func (m *SessionManager) SendResize(sessionID string, rows, cols uint32) error {
	conn := m.connFor(sessionID)
	if conn == nil {
		return ErrNoConnectorStream
	}
	return sendLocked(conn, &connectorpb.ControlPlaneStreamMessage{Msg: &connectorpb.ControlPlaneStreamMessage_Resize{
		Resize: &connectorpb.Resize{SessionId: sessionID, Rows: rows, Cols: cols},
	}})
}

// StartPortForward opens a port-forward session and pushes PortForwardStart.
func (m *SessionManager) StartPortForward(connectorID, user, pod, namespace string, ports []uint32) (*Session, error) {
	m.mu.Lock()
	conn := m.connectors[connectorID]
	if conn == nil {
		m.mu.Unlock()
		return nil, ErrNoConnectorStream
	}
	if len(m.sessions) >= m.max {
		m.mu.Unlock()
		return nil, ErrTooManyStreams
	}
	sess := &Session{
		ID:          uuid.New().String(),
		ConnectorID: connectorID,
		PfOutput:    make(chan PfChunk, sessionOutputBuffer),
		done:        make(chan struct{}),
	}
	m.mu.Unlock()

	err := sendLocked(conn, &connectorpb.ControlPlaneStreamMessage{Msg: &connectorpb.ControlPlaneStreamMessage_PfStart{
		PfStart: &connectorpb.PortForwardStart{SessionId: sess.ID, Pod: pod, Namespace: namespace, Ports: ports, Identity: identityFor(user)},
	}})
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	conn.sessions[sess.ID] = sess
	m.sessions[sess.ID] = sess
	m.mu.Unlock()
	return sess, nil
}

// SendPfOpen forwards a new-connection request to the session's connector.
func (m *SessionManager) SendPfOpen(sessionID string, connID, remotePort uint32) error {
	conn := m.connFor(sessionID)
	if conn == nil {
		return ErrNoConnectorStream
	}
	return sendLocked(conn, &connectorpb.ControlPlaneStreamMessage{Msg: &connectorpb.ControlPlaneStreamMessage_PfOpen{
		PfOpen: &connectorpb.PfOpen{SessionId: sessionID, ConnId: connID, RemotePort: remotePort},
	}})
}

// SendPfData forwards client->pod bytes for a connection.
func (m *SessionManager) SendPfData(sessionID string, connID uint32, data []byte) error {
	conn := m.connFor(sessionID)
	if conn == nil {
		return ErrNoConnectorStream
	}
	return sendLocked(conn, &connectorpb.ControlPlaneStreamMessage{Msg: &connectorpb.ControlPlaneStreamMessage_PfData{
		PfData: &connectorpb.PfData{SessionId: sessionID, ConnId: connID, Data: data},
	}})
}

// SendPfClose forwards a connection close to the connector.
func (m *SessionManager) SendPfClose(sessionID string, connID uint32) error {
	conn := m.connFor(sessionID)
	if conn == nil {
		return ErrNoConnectorStream
	}
	return sendLocked(conn, &connectorpb.ControlPlaneStreamMessage{Msg: &connectorpb.ControlPlaneStreamMessage_PfClose{
		PfClose: &connectorpb.PfClose{SessionId: sessionID, ConnId: connID},
	}})
}

func (m *SessionManager) connFor(sessionID string) *connectorConn {
	m.mu.Lock()
	defer m.mu.Unlock()
	sess := m.sessions[sessionID]
	if sess == nil {
		return nil
	}
	return m.connectors[sess.ConnectorID]
}

// Route delivers a connector message to its session.
func (m *SessionManager) Route(msg *connectorpb.ConnectorStreamMessage) {
	switch v := msg.GetMsg().(type) {
	case *connectorpb.ConnectorStreamMessage_Output:
		if sess := m.lookup(v.Output.GetSessionId()); sess != nil {
			select {
			case sess.Output <- StreamChunk{Type: v.Output.GetType(), Data: v.Output.GetData()}:
			default:
				// Slow client: cancel rather than block the shared recv loop.
				m.Cancel(sess.ID)
			}
		}
	case *connectorpb.ConnectorStreamMessage_Exit:
		if sess := m.lookup(v.Exit.GetSessionId()); sess != nil {
			m.dropSession(sess.ID)
			sess.close(v.Exit.GetExitCode(), v.Exit.GetErrorMessage())
		}
	case *connectorpb.ConnectorStreamMessage_PfReady:
		m.routePf(v.PfReady.GetSessionId(), PfChunk{Kind: PfKindReady})
	case *connectorpb.ConnectorStreamMessage_PfData:
		m.routePf(v.PfData.GetSessionId(), PfChunk{Kind: PfKindData, ConnID: v.PfData.GetConnId(), Data: v.PfData.GetData()})
	case *connectorpb.ConnectorStreamMessage_PfClose:
		m.routePf(v.PfClose.GetSessionId(), PfChunk{Kind: PfKindClose, ConnID: v.PfClose.GetConnId()})
	case *connectorpb.ConnectorStreamMessage_PfConnError:
		m.routePf(v.PfConnError.GetSessionId(), PfChunk{Kind: PfKindConnError, ConnID: v.PfConnError.GetConnId(), Err: v.PfConnError.GetError()})
	case *connectorpb.ConnectorStreamMessage_PfSessionError:
		m.routePf(v.PfSessionError.GetSessionId(), PfChunk{Kind: PfKindSessionError, Err: v.PfSessionError.GetError()})
	}
}

// routePf delivers a port-forward chunk to its session, cancelling the session
// if the client is too slow to drain (bounded blast radius — never blocks the
// shared recv loop).
func (m *SessionManager) routePf(sessionID string, chunk PfChunk) {
	sess := m.lookup(sessionID)
	if sess == nil || sess.PfOutput == nil {
		return
	}
	select {
	case sess.PfOutput <- chunk:
	default:
		m.Cancel(sess.ID)
	}
}

// Cancel sends CancelStream to the connector and ends the session.
func (m *SessionManager) Cancel(sessionID string) {
	m.mu.Lock()
	sess := m.sessions[sessionID]
	var conn *connectorConn
	if sess != nil {
		conn = m.connectors[sess.ConnectorID]
	}
	m.mu.Unlock()
	if sess == nil {
		return
	}
	if conn != nil {
		// Best-effort: if the stream is already broken the connector will detect the
		// disconnect independently, and the session is closed below regardless.
		sendLocked(conn, &connectorpb.ControlPlaneStreamMessage{Msg: &connectorpb.ControlPlaneStreamMessage_Cancel{ //nolint:errcheck
			Cancel: &connectorpb.CancelStream{SessionId: sessionID},
		}})
	}
	m.dropSession(sessionID)
	sess.close(-1, "canceled")
}

// CancelCommand asks the connector to stop the one-shot command requestID, on
// its stream as a CancelStream with that id; the connector kills its kubectl.
// A connector that runs no such command, one before v0.4.0 included, ignores
// the id as it ignores any unknown session, so no capability is needed. Best-effort:
// without a stream the command runs to its own timeout, as before.
func (m *SessionManager) CancelCommand(connectorID, requestID string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	conn := m.connectors[connectorID]
	m.mu.Unlock()
	if conn != nil {
		sendLocked(conn, &connectorpb.ControlPlaneStreamMessage{Msg: &connectorpb.ControlPlaneStreamMessage_Cancel{ //nolint:errcheck
			Cancel: &connectorpb.CancelStream{SessionId: requestID},
		}})
	}
}

func (m *SessionManager) lookup(id string) *Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sessions[id]
}

func (m *SessionManager) dropSession(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if sess := m.sessions[id]; sess != nil {
		if conn := m.connectors[sess.ConnectorID]; conn != nil {
			delete(conn.sessions, id)
		}
	}
	delete(m.sessions, id)
}

func sendLocked(conn *connectorConn, msg *connectorpb.ControlPlaneStreamMessage) error {
	conn.mu.Lock()
	defer conn.mu.Unlock()
	return conn.sender.Send(msg)
}
