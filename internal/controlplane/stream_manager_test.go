package controlplane

import (
	"sync"
	"testing"
	"time"

	"github.com/why-xn/kbridge/api/proto/connectorpb"
)

type fakeSender struct {
	mu   sync.Mutex
	sent []*connectorpb.ControlPlaneStreamMessage
}

func (f *fakeSender) Send(m *connectorpb.ControlPlaneStreamMessage) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, m)
	return nil
}

func (f *fakeSender) sentMessages() []*connectorpb.ControlPlaneStreamMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]*connectorpb.ControlPlaneStreamMessage, len(f.sent))
	copy(out, f.sent)
	return out
}

func (f *fakeSender) lastStart() *connectorpb.StartStream {
	msgs := f.sentMessages()
	for _, m := range msgs {
		if s := m.GetStart(); s != nil {
			return s
		}
	}
	return nil
}

func TestSessionManager_StartRoutesOutputAndExit(t *testing.T) {
	m := NewSessionManager(10)
	snd := &fakeSender{}
	m.RegisterConnectorStream("connector-1", snd)

	sess, err := m.Start("connector-1", "", []string{"logs", "-f", "p"}, "app")
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	msgs := snd.sentMessages()
	if len(msgs) != 1 || msgs[0].GetStart() == nil {
		t.Fatalf("expected one StartStream sent, got %+v", msgs)
	}
	sid := msgs[0].GetStart().GetSessionId()

	m.Route(&connectorpb.ConnectorStreamMessage{Msg: &connectorpb.ConnectorStreamMessage_Output{
		Output: &connectorpb.StreamOutput{SessionId: sid, Type: connectorpb.OutputType_OUTPUT_TYPE_STDOUT, Data: []byte("hello\n")},
	}})
	select {
	case chunk := <-sess.Output:
		if string(chunk.Data) != "hello\n" {
			t.Errorf("got %q", chunk.Data)
		}
	case <-time.After(time.Second):
		t.Fatal("no output chunk")
	}

	m.Route(&connectorpb.ConnectorStreamMessage{Msg: &connectorpb.ConnectorStreamMessage_Exit{
		Exit: &connectorpb.StreamExit{SessionId: sid, ExitCode: 0},
	}})
	code, _ := sess.Wait()
	if code != 0 {
		t.Errorf("want exit 0, got %d", code)
	}
}

func TestSessionManager_StartWithoutConnectorStream(t *testing.T) {
	m := NewSessionManager(10)
	if _, err := m.Start("missing", "", []string{"logs"}, ""); err == nil {
		t.Fatal("expected error when connector has no open stream")
	}
}

func TestSessionManager_MaxConcurrent(t *testing.T) {
	m := NewSessionManager(1)
	m.RegisterConnectorStream("a", &fakeSender{})
	if _, err := m.Start("a", "", []string{"logs"}, ""); err != nil {
		t.Fatalf("first start: %v", err)
	}
	if _, err := m.Start("a", "", []string{"logs"}, ""); err == nil {
		t.Fatal("expected ErrTooManyStreams on second start")
	}
}

func TestSessionManager_CancelSendsCancel(t *testing.T) {
	m := NewSessionManager(10)
	snd := &fakeSender{}
	m.RegisterConnectorStream("a", snd)
	sess, _ := m.Start("a", "", []string{"logs"}, "")
	m.Cancel(sess.ID)
	found := false
	for _, msg := range snd.sentMessages() {
		if msg.GetCancel() != nil && msg.GetCancel().GetSessionId() == sess.ID {
			found = true
		}
	}
	if !found {
		t.Error("expected CancelStream to be sent")
	}
}

func TestSessionManager_ConnectorDisconnectClosesSessions(t *testing.T) {
	m := NewSessionManager(10)
	snd := &fakeSender{}
	m.RegisterConnectorStream("a", snd)
	sess, _ := m.Start("a", "", []string{"logs"}, "")
	m.UnregisterConnectorStream("a", snd)
	if _, ok := <-sess.Output; ok {
		t.Error("expected output channel closed after disconnect")
	}
}

// A connector that reopened its stream keeps it when the old handler exits.
func TestSessionManager_UnregisterOnlyCurrentStream(t *testing.T) {
	old, current := &fakeSender{}, &fakeSender{}
	tests := []struct {
		name       string
		unregister streamSender
		want       bool
	}{
		{"current stream is removed", current, true},
		{"stale stream leaves the current one", old, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := NewSessionManager(10)
			m.RegisterConnectorStream("a", old)
			m.RegisterConnectorStream("a", current)
			if got := m.UnregisterConnectorStream("a", tt.unregister); got != tt.want {
				t.Fatalf("UnregisterConnectorStream = %v, want %v", got, tt.want)
			}
			_, err := m.Start("a", "", []string{"logs"}, "")
			if (err == nil) == tt.want {
				t.Fatalf("start after unregister: err=%v, want stream kept=%v", err, !tt.want)
			}
		})
	}
}

// recordingSender captures messages sent to a connector.
type recordingSender struct {
	mu   sync.Mutex
	msgs []*connectorpb.ControlPlaneStreamMessage
}

func (r *recordingSender) Send(m *connectorpb.ControlPlaneStreamMessage) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.msgs = append(r.msgs, m)
	return nil
}

func (r *recordingSender) last() *connectorpb.ControlPlaneStreamMessage {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.msgs) == 0 {
		return nil
	}
	return r.msgs[len(r.msgs)-1]
}

func TestSessionManager_PortForward(t *testing.T) {
	m := NewSessionManager(10)
	rs := &recordingSender{}
	m.RegisterConnectorStream("a1", rs)

	sess, err := m.StartPortForward("a1", "", "pod", "ns", []uint32{5432})
	if err != nil {
		t.Fatalf("start pf: %v", err)
	}
	if st := rs.last().GetPfStart(); st == nil || st.GetPod() != "pod" || len(st.GetPorts()) != 1 {
		t.Fatalf("PortForwardStart wrong: %+v", rs.last())
	}

	if err := m.SendPfOpen(sess.ID, 1, 5432); err != nil {
		t.Fatal(err)
	}
	if o := rs.last().GetPfOpen(); o == nil || o.GetConnId() != 1 || o.GetRemotePort() != 5432 {
		t.Fatalf("PfOpen wrong: %+v", rs.last())
	}
	if err := m.SendPfData(sess.ID, 1, []byte("x")); err != nil {
		t.Fatal(err)
	}
	if d := rs.last().GetPfData(); d == nil || d.GetConnId() != 1 || string(d.GetData()) != "x" {
		t.Fatalf("PfData wrong: %+v", rs.last())
	}

	// Connector->control plane routing lands on PfOutput.
	m.Route(&connectorpb.ConnectorStreamMessage{Msg: &connectorpb.ConnectorStreamMessage_PfReady{PfReady: &connectorpb.PfReady{SessionId: sess.ID}}})
	if c := <-sess.PfOutput; c.Kind != PfKindReady {
		t.Fatalf("want PfKindReady, got %+v", c)
	}
	m.Route(&connectorpb.ConnectorStreamMessage{Msg: &connectorpb.ConnectorStreamMessage_PfData{PfData: &connectorpb.PfData{SessionId: sess.ID, ConnId: 1, Data: []byte("hi")}}})
	if c := <-sess.PfOutput; c.Kind != PfKindData || c.ConnID != 1 || string(c.Data) != "hi" {
		t.Fatalf("want PfData chunk, got %+v", c)
	}

	if err := m.SendPfOpen("nope", 1, 1); err != ErrNoConnectorStream {
		t.Fatalf("unknown session: want ErrNoConnectorStream, got %v", err)
	}
}

func TestSessionManager_StartInteractiveAndControl(t *testing.T) {
	m := NewSessionManager(10)
	rs := &recordingSender{}
	m.RegisterConnectorStream("connector-1", rs)

	sess, err := m.StartInteractive("connector-1", "", []string{"exec", "-i", "-t", "p", "--", "sh"}, "ns", 40, 120)
	if err != nil {
		t.Fatalf("start interactive: %v", err)
	}
	start := rs.last().GetStart()
	if start == nil || !start.GetTty() || start.GetRows() != 40 || start.GetCols() != 120 {
		t.Fatalf("StartStream tty/size wrong: %+v", start)
	}

	if err := m.SendStdin(sess.ID, []byte("ls\n")); err != nil {
		t.Fatalf("send stdin: %v", err)
	}
	if sd := rs.last().GetStdin(); sd == nil || sd.GetSessionId() != sess.ID || string(sd.GetData()) != "ls\n" {
		t.Fatalf("StdinData wrong: %+v", rs.last())
	}

	if err := m.SendResize(sess.ID, 50, 200); err != nil {
		t.Fatalf("send resize: %v", err)
	}
	if rz := rs.last().GetResize(); rz == nil || rz.GetRows() != 50 || rz.GetCols() != 200 {
		t.Fatalf("Resize wrong: %+v", rs.last())
	}

	if err := m.SendStdin("nope", []byte("x")); err != ErrNoConnectorStream {
		t.Fatalf("unknown session: want ErrNoConnectorStream, got %v", err)
	}
}
