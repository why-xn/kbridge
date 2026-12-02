package connector

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"net"
	"os/exec"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/why-xn/kbridge/api/proto/connectorpb"
	"github.com/why-xn/kbridge/internal/kubeargs"
)

var forwardLineRe = regexp.MustCompile(`Forwarding from 127\.0\.0\.1:(\d+) -> (\d+)`)

// parseForwardLine extracts (remote, local) from a kubectl "Forwarding from
// 127.0.0.1:LOCAL -> REMOTE" line. ok=false for non-matching / non-IPv4 lines.
func parseForwardLine(line string) (remote, local uint16, ok bool) {
	mtch := forwardLineRe.FindStringSubmatch(line)
	if mtch == nil {
		return 0, 0, false
	}
	l, _ := strconv.Atoi(mtch[1])
	r, _ := strconv.Atoi(mtch[2])
	return uint16(r), uint16(l), true
}

// pfConn holds a single forwarded TCP connection and its bounded inbound write channel.
type pfConn struct {
	conn net.Conn
	in   chan []byte
}

// pfSession fans connections out to per-remote-port local kubectl listeners.
type pfSession struct {
	sessionID     string
	remoteToLocal map[uint16]uint16
	send          func(*connectorpb.ConnectorStreamMessage)

	mu    sync.Mutex
	conns map[uint32]*pfConn
}

func newPfSession(sessionID string, remoteToLocal map[uint16]uint16, send func(*connectorpb.ConnectorStreamMessage)) *pfSession {
	return &pfSession{
		sessionID:     sessionID,
		remoteToLocal: remoteToLocal,
		send:          send,
		conns:         make(map[uint32]*pfConn),
	}
}

func (s *pfSession) connError(connID uint32, msg string) {
	s.send(&connectorpb.ConnectorStreamMessage{Msg: &connectorpb.ConnectorStreamMessage_PfConnError{
		PfConnError: &connectorpb.PfConnError{SessionId: s.sessionID, ConnId: connID, Error: msg},
	}})
}

// open dials the local kubectl listener for remotePort and starts pumping bytes.
func (s *pfSession) open(connID uint32, remotePort uint16) {
	local, ok := s.remoteToLocal[remotePort]
	if !ok {
		s.connError(connID, fmt.Sprintf("no forward for remote port %d", remotePort))
		return
	}
	conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", local))
	if err != nil {
		s.connError(connID, fmt.Sprintf("dial: %v", err))
		return
	}
	pc := &pfConn{conn: conn, in: make(chan []byte, 32)}
	s.mu.Lock()
	s.conns[connID] = pc
	s.mu.Unlock()

	// writer goroutine: drains pc.in so data() never blocks the recv loop.
	go func() {
		for d := range pc.in {
			if _, err := pc.conn.Write(d); err != nil {
				break
			}
		}
	}()

	// reader goroutine: pumps bytes from the pod socket back upstream.
	go func() {
		buf := make([]byte, 32*1024)
		for {
			n, rerr := conn.Read(buf)
			if n > 0 {
				chunk := make([]byte, n)
				copy(chunk, buf[:n])
				s.send(&connectorpb.ConnectorStreamMessage{Msg: &connectorpb.ConnectorStreamMessage_PfData{
					PfData: &connectorpb.PfData{SessionId: s.sessionID, ConnId: connID, Data: chunk},
				}})
			}
			if rerr != nil {
				break
			}
		}
		s.closeConn(connID)
		s.send(&connectorpb.ConnectorStreamMessage{Msg: &connectorpb.ConnectorStreamMessage_PfClose{
			PfClose: &connectorpb.PfClose{SessionId: s.sessionID, ConnId: connID},
		}})
	}()
}

func (s *pfSession) data(connID uint32, data []byte) {
	s.mu.Lock()
	pc := s.conns[connID]
	s.mu.Unlock()
	if pc == nil {
		return
	}
	select {
	case pc.in <- data:
	default:
		// Write channel full: slow/stuck connection — close it and report.
		s.closeConn(connID)
		s.connError(connID, "write buffer full: connection dropped")
	}
}

func (s *pfSession) closeConn(connID uint32) {
	s.mu.Lock()
	pc := s.conns[connID]
	delete(s.conns, connID)
	s.mu.Unlock()
	if pc != nil {
		close(pc.in)
		_ = pc.conn.Close()
	}
}

func (s *pfSession) shutdown() {
	s.mu.Lock()
	conns := s.conns
	s.conns = make(map[uint32]*pfConn)
	s.mu.Unlock()
	for _, pc := range conns {
		close(pc.in)
		_ = pc.conn.Close()
	}
}

// startKubectlPortForward spawns kubectl, parses the Forwarding lines into a
// remote->local map, and returns it once all ports are mapped. The caller emits
// PfReady, waits for cmd, then calls release. On early kubectl failure it
// returns an error (-> PfSessionError).
func (e *KubectlExecutor) startKubectlPortForward(ctx context.Context, id Identity, pod, namespace string, ports []uint32) (map[uint16]uint16, *exec.Cmd, func(), error) {
	args := []string{"port-forward"}
	if namespace != "" {
		args = append(args, "-n", namespace)
	}
	args = append(args, pod)
	for _, p := range ports {
		args = append(args, fmt.Sprintf(":%d", p))
	}
	cmd, nonce, release, err := e.checkedCommand(ctx, id, kubeargs.CheckPortForward, args)
	if err != nil {
		return nil, nil, nil, err
	}
	scrub := func(b []byte) []byte { return withoutArgs(b, e.window.KubectlArgs(nonce)) }
	m, err := establishForward(ctx, cmd, len(ports), scrub)
	if err != nil {
		release()
		return nil, nil, nil, err
	}
	return m, cmd, release, nil
}

// headWriter keeps the first max bytes written to it.
type headWriter struct {
	buf []byte
	max int
}

func (w *headWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p[:min(len(p), max(w.max-len(w.buf), 0))]...)
	return len(p), nil
}

// withReason appends the first line of kubectl's stderr to err.
func withReason(err error, stderr []byte) error {
	line, _, _ := bytes.Cut(bytes.TrimSpace(stderr), []byte("\n"))
	if len(line) == 0 {
		return err
	}
	return fmt.Errorf("%w: %s", err, line)
}

// establishForward starts cmd and waits for all n ports to be mapped. On
// failure the process has exited by the time it returns, and the error ends
// with kubectl's first stderr line, scrubbed of the connector's arguments.
func establishForward(ctx context.Context, cmd *exec.Cmd, n int, scrub func([]byte) []byte) (map[uint16]uint16, error) {
	cmd.WaitDelay = 500 * time.Millisecond
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("stdout pipe: %w", err)
	}
	stderr := &headWriter{max: 4096} // a long session's per-connection errors must not grow it
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("starting kubectl port-forward: %w", err)
	}

	type scanResult struct {
		m   map[uint16]uint16
		err error
	}
	scanDone := make(chan scanResult, 1)
	go func() {
		m := make(map[uint16]uint16)
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() && len(m) < n {
			if remote, local, ok := parseForwardLine(scanner.Text()); ok {
				m[remote] = local
			}
		}
		if len(m) < n {
			scanDone <- scanResult{err: fmt.Errorf("kubectl port-forward did not establish all ports")}
			return
		}
		scanDone <- scanResult{m: m}
	}()

	select {
	case res := <-scanDone:
		if res.err != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return nil, withReason(res.err, scrub(stderr.buf))
		}
		return res.m, nil
	case <-time.After(15 * time.Second):
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, fmt.Errorf("kubectl port-forward establishment timed out")
	case <-ctx.Done():
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, fmt.Errorf("kubectl port-forward canceled during establishment")
	}
}
