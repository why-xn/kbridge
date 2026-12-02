package connector

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/why-xn/kbridge/api/proto/connectorpb"
)

const streamReconnectDelay = 3 * time.Second

func outputTypeFor(stdout bool) connectorpb.OutputType {
	if stdout {
		return connectorpb.OutputType_OUTPUT_TYPE_STDOUT
	}
	return connectorpb.OutputType_OUTPUT_TYPE_STDERR
}

// runStream maintains the persistent OpenStream connection, reconnecting until
// ctx is cancelled or the control plane refuses it because a newer connector
// replaced this one.
func (a *Connector) runStream(ctx context.Context) {
	for ctx.Err() == nil {
		client, id := a.currentClient()
		err := a.openAndServeStream(ctx, client, id)
		if a.replacedFor(err, id) != nil {
			a.markReplaced()
			return
		}
		if err != nil && ctx.Err() == nil {
			log.Printf("stream closed: %v; reconnecting in %s", err, streamReconnectDelay)
			select {
			case <-time.After(streamReconnectDelay):
			case <-ctx.Done():
				return
			}
		}
	}
}

func (a *Connector) openAndServeStream(ctx context.Context, client connectorpb.ConnectorServiceClient, connectorID string) error {
	stream, err := client.OpenStream(ctx)
	if err != nil {
		return err
	}
	if err := stream.Send(&connectorpb.ConnectorStreamMessage{Msg: &connectorpb.ConnectorStreamMessage_Register{
		Register: &connectorpb.StreamRegister{ConnectorId: connectorID},
	}}); err != nil {
		return err
	}
	log.Printf("Opened command stream to control plane")

	var mu sync.Mutex // guards stream.Send across session goroutines
	sessions := newSessionCancels()
	// When the stream tears down (drop, error, or ctx cancel), cancel every
	// in-flight session so its kubectl process is killed rather than orphaned
	// until connector shutdown.
	defer sessions.cancelAll()

	for {
		msg, err := stream.Recv()
		if err != nil {
			return err
		}
		switch v := msg.GetMsg().(type) {
		case *connectorpb.ControlPlaneStreamMessage_Start:
			sctx, cancel := context.WithCancel(ctx)
			sid := v.Start.GetSessionId()
			if v.Start.GetTty() {
				stdin := make(chan []byte, 16)
				resize := make(chan [2]uint16, 4)
				sessions.add(sid, cancel, stdin, resize)
				go func(start *connectorpb.StartStream) {
					defer sessions.cancel(sid)
					a.runInteractiveSession(sctx, &mu, stream, start, stdin, resize)
				}(v.Start)
			} else {
				stdin := make(chan []byte, 16)
				sessions.add(sid, cancel, stdin, nil)
				go func(start *connectorpb.StartStream) {
					defer sessions.cancel(sid) // cancel + forget on completion
					a.runStreamSession(sctx, &mu, stream, start, stdin)
				}(v.Start)
			}
		case *connectorpb.ControlPlaneStreamMessage_Stdin:
			sessions.stdinTo(v.Stdin.GetSessionId(), v.Stdin.GetData())
			if v.Stdin.GetEof() {
				sessions.closeStdin(v.Stdin.GetSessionId())
			}
		case *connectorpb.ControlPlaneStreamMessage_Resize:
			sessions.resizeTo(v.Resize.GetSessionId(), uint16(v.Resize.GetRows()), uint16(v.Resize.GetCols()))
		case *connectorpb.ControlPlaneStreamMessage_Cancel:
			// The id names a stream session or a one-shot command whose client went away.
			sessions.cancel(v.Cancel.GetSessionId())
			a.commands.cancel(v.Cancel.GetSessionId())
		case *connectorpb.ControlPlaneStreamMessage_PfStart:
			sctx, cancel := context.WithCancel(ctx)
			sid := v.PfStart.GetSessionId()
			sessions.add(sid, cancel, nil, nil)
			go func(start *connectorpb.PortForwardStart) {
				defer sessions.cancel(sid)
				a.runPortForwardSession(sctx, &mu, stream, start, sessions)
			}(v.PfStart)
		case *connectorpb.ControlPlaneStreamMessage_PfOpen:
			if pf := sessions.pfFor(v.PfOpen.GetSessionId()); pf != nil {
				pf.open(v.PfOpen.GetConnId(), uint16(v.PfOpen.GetRemotePort()))
			}
		case *connectorpb.ControlPlaneStreamMessage_PfData:
			if pf := sessions.pfFor(v.PfData.GetSessionId()); pf != nil {
				pf.data(v.PfData.GetConnId(), v.PfData.GetData())
			}
		case *connectorpb.ControlPlaneStreamMessage_PfClose:
			if pf := sessions.pfFor(v.PfClose.GetSessionId()); pf != nil {
				pf.closeConn(v.PfClose.GetConnId())
			}
		}
	}
}

func (a *Connector) runPortForwardSession(ctx context.Context, mu *sync.Mutex, stream connectorpb.ConnectorService_OpenStreamClient, start *connectorpb.PortForwardStart, sessions *sessionCancels) {
	sid := start.GetSessionId()
	send := func(m *connectorpb.ConnectorStreamMessage) {
		mu.Lock()
		defer mu.Unlock()
		_ = stream.Send(m)
	}
	id := Identity{User: start.GetIdentity().GetUser(), RequestID: sid}
	m, cmd, release, err := a.executor.startKubectlPortForward(ctx, id, start.GetPod(), start.GetNamespace(), start.GetPorts())
	if err != nil {
		send(&connectorpb.ConnectorStreamMessage{Msg: &connectorpb.ConnectorStreamMessage_PfSessionError{
			PfSessionError: &connectorpb.PfSessionError{SessionId: sid, Error: err.Error()},
		}})
		return
	}
	defer release() // runs last: after pf.shutdown and once kubectl has exited
	pf := newPfSession(sid, m, send)
	sessions.setPf(sid, pf)
	defer pf.shutdown()

	send(&connectorpb.ConnectorStreamMessage{Msg: &connectorpb.ConnectorStreamMessage_PfReady{PfReady: &connectorpb.PfReady{SessionId: sid}}})

	// Block until ctx cancel (session end / stream drop) or kubectl exits.
	waitCh := make(chan struct{})
	go func() { _ = cmd.Wait(); close(waitCh) }()
	select {
	case <-ctx.Done():
		_ = cmd.Process.Kill()
		<-waitCh
	case <-waitCh:
	}
}

type streamSession struct {
	cancel context.CancelFunc
	stdin  chan []byte
	resize chan [2]uint16
	pf     *pfSession
}

// sessionCancels tracks in-flight stream sessions, guaranteeing cancellation
// on stream teardown and routing stdin/resize to the right session.
type sessionCancels struct {
	mu       sync.Mutex
	sessions map[string]*streamSession
}

func newSessionCancels() *sessionCancels {
	return &sessionCancels{sessions: make(map[string]*streamSession)}
}

func (s *sessionCancels) add(id string, cancel context.CancelFunc, stdin chan []byte, resize chan [2]uint16) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[id] = &streamSession{cancel: cancel, stdin: stdin, resize: resize}
}

// cancel cancels and forgets a single session; it is a no-op for an unknown id
// and safe to call more than once (e.g. session completion after an explicit
// cancel).
func (s *sessionCancels) cancel(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sess := s.sessions[id]; sess != nil {
		sess.cancel()
		delete(s.sessions, id)
	}
}

// cancelAll cancels and forgets every tracked session.
func (s *sessionCancels) cancelAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, sess := range s.sessions {
		sess.cancel()
		delete(s.sessions, id)
	}
}

func (s *sessionCancels) stdinTo(id string, data []byte) {
	if len(data) == 0 {
		return
	}
	s.mu.Lock()
	var ch chan []byte
	if sess := s.sessions[id]; sess != nil {
		ch = sess.stdin
	}
	s.mu.Unlock()
	if ch != nil {
		select {
		case ch <- data:
		case <-time.After(time.Second): // drop if the session is wedged; never block recv loop
		}
	}
}

// closeStdin closes a session's stdin channel so the process sees EOF. Like
// stdinTo it is only called from the stream receive loop, so it never races a
// send on the same channel.
func (s *sessionCancels) closeStdin(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sess := s.sessions[id]; sess != nil && sess.stdin != nil {
		close(sess.stdin)
		sess.stdin = nil
	}
}

func (s *sessionCancels) resizeTo(id string, rows, cols uint16) {
	s.mu.Lock()
	sess := s.sessions[id]
	s.mu.Unlock()
	if sess != nil && sess.resize != nil {
		select {
		case sess.resize <- [2]uint16{rows, cols}:
		default: // resize is best-effort; coalesce by dropping
		}
	}
}

func (s *sessionCancels) setPf(id string, pf *pfSession) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sess := s.sessions[id]; sess != nil {
		sess.pf = pf
	}
}

func (s *sessionCancels) pfFor(id string) *pfSession {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sess := s.sessions[id]; sess != nil {
		return sess.pf
	}
	return nil
}

func (s *sessionCancels) len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions)
}

func (a *Connector) runStreamSession(ctx context.Context, mu *sync.Mutex, stream connectorpb.ConnectorService_OpenStreamClient, start *connectorpb.StartStream, stdin <-chan []byte) {
	sid := start.GetSessionId()
	send := func(m *connectorpb.ConnectorStreamMessage) {
		mu.Lock()
		defer mu.Unlock()
		_ = stream.Send(m)
	}
	code, err := a.executor.ExecuteInteractiveNoTTY(ctx, Identity{User: start.GetIdentity().GetUser(), RequestID: sid}, start.GetCommand(), start.GetNamespace(), stdin,
		func(stdout bool, data []byte) {
			send(&connectorpb.ConnectorStreamMessage{Msg: &connectorpb.ConnectorStreamMessage_Output{
				Output: &connectorpb.StreamOutput{SessionId: sid, Type: outputTypeFor(stdout), Data: data},
			}})
		})
	errMsg := ""
	if err != nil {
		errMsg = err.Error()
		code = -1
	}
	send(&connectorpb.ConnectorStreamMessage{Msg: &connectorpb.ConnectorStreamMessage_Exit{
		Exit: &connectorpb.StreamExit{SessionId: sid, ExitCode: int32(code), ErrorMessage: errMsg},
	}})
}

func (a *Connector) runInteractiveSession(ctx context.Context, mu *sync.Mutex, stream connectorpb.ConnectorService_OpenStreamClient, start *connectorpb.StartStream, stdin <-chan []byte, resize <-chan [2]uint16) {
	sid := start.GetSessionId()
	send := func(m *connectorpb.ConnectorStreamMessage) {
		mu.Lock()
		defer mu.Unlock()
		_ = stream.Send(m)
	}
	code, err := a.executor.ExecuteInteractive(ctx, Identity{User: start.GetIdentity().GetUser(), RequestID: sid}, start.GetCommand(), start.GetNamespace(),
		uint16(start.GetRows()), uint16(start.GetCols()), stdin, resize,
		func(data []byte) {
			send(&connectorpb.ConnectorStreamMessage{Msg: &connectorpb.ConnectorStreamMessage_Output{
				Output: &connectorpb.StreamOutput{SessionId: sid, Type: connectorpb.OutputType_OUTPUT_TYPE_STDOUT, Data: data},
			}})
		})
	errMsg := ""
	if err != nil {
		errMsg = err.Error()
		code = -1
	}
	send(&connectorpb.ConnectorStreamMessage{Msg: &connectorpb.ConnectorStreamMessage_Exit{
		Exit: &connectorpb.StreamExit{SessionId: sid, ExitCode: int32(code), ErrorMessage: errMsg},
	}})
}
