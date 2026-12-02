package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/why-xn/kbridge/api/proto/connectorpb"
	"github.com/why-xn/kbridge/internal/execframe"
)

// runExecBridge relays an interactive session between the CLI (upstream frames
// in, downstream frames out) and the connector (via the SessionManager). It is
// transport-agnostic so it can be unit-tested over pipes.
//
// It returns (exitCode, errMsg) from the session so the caller does not need
// to call sess.Wait() again — every return path closes the session exactly once.
func runExecBridge(ctx context.Context, upstream io.Reader, downstream io.Writer, sess *Session, sm *SessionManager, flush func()) (int32, string) {
	// The upstream goroutine only forwards stdin. A clean half-close (io.EOF) is
	// relayed so the remote process sees EOF on its stdin; any other read error
	// (e.g. post-EXIT body close) just stops forwarding. It must NOT call
	// sm.Cancel: true client disconnect is detected by the downstream select's
	// <-ctx.Done() branch.
	go func() {
		for {
			t, payload, err := execframe.Decode(upstream)
			if err == io.EOF {
				_ = sm.CloseStdin(sess.ID)
				return
			}
			if err != nil {
				return // stop forwarding on any error; cancel is handled downstream
			}
			switch t {
			case execframe.Stdin:
				_ = sm.SendStdin(sess.ID, payload)
			case execframe.Resize:
				if rows, cols, e := execframe.DecodeResize(payload); e == nil {
					_ = sm.SendResize(sess.ID, uint32(rows), uint32(cols))
				}
			}
		}
	}()

	for {
		select {
		case <-ctx.Done():
			sm.Cancel(sess.ID)
			return sess.Wait()
		case chunk, ok := <-sess.Output:
			if !ok {
				// Output closed: session is already closed by the exit/cancel path.
				code, errMsg := sess.Wait()
				_ = execframe.Encode(downstream, execframe.Exit, execframe.EncodeExit(code, errMsg))
				flush()
				return code, errMsg
			}
			ft := execframe.Stdout
			if chunk.Type == connectorpb.OutputType_OUTPUT_TYPE_STDERR {
				ft = execframe.Stderr
			}
			_ = execframe.Encode(downstream, ft, chunk.Data)
			flush()
		}
	}
}

// clampDim clamps a terminal dimension to [1, 65535] before uint16 conversion,
// preventing wrap-around from absurd values such as rows=70000.
func clampDim(n int) uint16 {
	if n < 1 {
		return 1
	}
	if n > 65535 {
		return 65535
	}
	return uint16(n)
}

// buildExecArgs assembles kubectl args so that command[0] is the verb, exec or
// attach (RBAC reads the verb from there); attach takes no command.
func buildExecArgs(verb, pod, container string, command []string, tty bool) []string {
	args := []string{verb, "-i"}
	if tty {
		args = append(args, "-t")
	}
	args = append(args, pod)
	if container != "" {
		args = append(args, "-c", container)
	}
	if len(command) == 0 {
		return args
	}
	args = append(args, "--")
	return append(args, command...)
}

// auditLine is the interactive command as the audit log shows it.
func auditLine(verb, pod string, command []string) []string {
	if len(command) == 0 {
		return []string{verb, pod}
	}
	return append([]string{verb, pod, "--"}, command...)
}

// interactiveArgs reads the kubectl line the interactive route runs from its
// query: exec needs a command, attach takes none, and no other verb runs here.
func interactiveArgs(c *gin.Context) ([]string, error) {
	verb, pod, command := c.DefaultQuery("verb", "exec"), c.Query("pod"), c.QueryArray("command")
	switch {
	case pod == "":
		return nil, errors.New("pod is required")
	case verb != "exec" && verb != "attach":
		return nil, fmt.Errorf("verb must be exec or attach, not %q", verb)
	case verb == "exec" && len(command) == 0:
		return nil, errors.New("command is required")
	case verb == "attach" && len(command) > 0:
		return nil, errors.New("attach takes no command: it joins the container's own process")
	}
	return buildExecArgs(verb, pod, c.Query("container"), command, c.Query("tty") == "true"), nil
}

// handleExecAttach runs an interactive `kubectl exec -it` or `kubectl attach -it`
// over an HTTP/2 bidirectional stream.
func (s *HTTPServer) handleExecAttach(c *gin.Context) {
	clusterName := c.Param("name")
	args, err := interactiveArgs(c)
	if err != nil {
		respondError(c, http.StatusBadRequest, KindUsage, err.Error())
		return
	}
	tty := c.Query("tty") == "true"
	rows := atoiDefault(c.Query("rows"), 24)
	cols := atoiDefault(c.Query("cols"), 80)
	namespace := c.Query("namespace")

	req := ExecRequest{Command: args, Namespace: namespace, interactive: true}
	connector, ok := s.connectedConnector(c, clusterName, req)
	if !ok {
		return
	}
	if !requireImpersonation(c, connector) || !s.authorizeExec(c, connector, clusterName, &req) {
		return // 503/403 + denied audit already written
	}

	var sess *Session
	if tty {
		sess, err = s.sessions.StartInteractive(connector.ID, req.User, args, namespace, clampDim(rows), clampDim(cols))
	} else {
		sess, err = s.sessions.StartWithStdin(connector.ID, req.User, args, namespace)
	}
	if err != nil {
		if err == ErrTooManyStreams {
			respondError(c, http.StatusTooManyRequests, KindUnavailable, "too many concurrent streams")
			return
		}
		respondError(c, http.StatusServiceUnavailable, KindClusterUnavailable, "exec unavailable for this cluster")
		return
	}

	// Send 200 headers immediately so the HTTP/2 client's Do() returns and the
	// client-side stdin goroutine can start. Without this flush the response
	// headers are not sent until the first Write, causing a deadlock: the server
	// waits for stdin (from the client) while the client waits for headers.
	c.Writer.WriteHeader(http.StatusOK)
	flusher, _ := c.Writer.(http.Flusher)
	flush := func() {
		if flusher != nil {
			flusher.Flush()
		}
	}
	flush()
	start := time.Now()

	exitCode, errMsg := runExecBridge(c.Request.Context(), c.Request.Body, c.Writer, sess, s.sessions, flush)

	// I3: distinguish canceled (slow-client via Route→Cancel or ctx cancel) from
	// failed (non-zero exit). Cancel closes the session with errMsg "canceled";
	// ctx.Done indicates a client-side disconnect cancel.
	status := AuditStatusSuccess
	if c.Request.Context().Err() != nil || errMsg == "canceled" {
		status = AuditStatusCanceled
	} else if exitCode != 0 || errMsg != "" {
		status = AuditStatusFailed
	}
	dur := time.Since(start).Milliseconds()
	ec := exitCode

	// I6: audit the logical command (exec <pod> -- <cmd>, attach <pod>) rather than
	// the raw kubectl args which include transport flags (-i/-t). Use req for authz
	// (unchanged); build a separate auditReq for the final audit record.
	auditReq := ExecRequest{Command: auditLine(args[0], c.Query("pod"), c.QueryArray("command")), Namespace: namespace}
	s.recordExecAudit(c, clusterName, auditReq, status, &ec, &dur, errMsg)
}
