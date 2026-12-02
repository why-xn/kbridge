package controlplane

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/why-xn/kbridge/api/proto/connectorpb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/status"
)

// DefaultHeartbeatInterval is the default interval between heartbeats in seconds.
const DefaultHeartbeatInterval = 30

// connectorKeepalive makes a vanished connector's stream end within about 10s. A pod
// that dies has its TCP connection closed by the kernel, but a node that
// disappears closes nothing, and without pings the stream would only be
// noticed dead at the 60s heartbeat timeout. MinTime matches Time so connector
// pings at that rate are not rejected as abuse.
var connectorKeepalive = []grpc.ServerOption{
	grpc.KeepaliveParams(keepalive.ServerParameters{Time: 5 * time.Second, Timeout: 5 * time.Second}),
	grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: 5 * time.Second, PermitWithoutStream: true}),
}

// logUnknownService logs a call to a service this control plane does not
// serve, which gRPC otherwise answers Unimplemented without a word. The
// agent of 0.3.1 and older is the expected caller.
func logUnknownService(_ any, stream grpc.ServerStream) error {
	method, _ := grpc.MethodFromServerStream(stream)
	if strings.HasPrefix(method, "/kbridge.agent.") {
		log.Printf("a kbridge agent of 0.3.1 or older called %s: replace it with kbridge-connector (CHANGELOG, Upgrading from 0.3.1-alpha.1)", method)
	} else {
		log.Printf("unknown gRPC method %q called", method)
	}
	return status.Errorf(codes.Unimplemented, "unknown method %s", method)
}

// GRPCServer handles gRPC requests from connectors.
type GRPCServer struct {
	connectorpb.UnimplementedConnectorServiceServer
	connectors *ConnectorStore
	cmdQueue   *CommandQueue
	authn      *ConnectorAuthenticator
	sessions   *SessionManager
	// policy computes desired cluster bindings; nil means no policy is loaded.
	policy *PolicyEngine
}

// NewGRPCServer creates a new gRPC server. connectors tracks live connector state for
// command routing; authn validates registration tokens against the persistent
// store and resolves their bound cluster. sessions manages bidi streaming
// sessions for connectors that have opened a persistent stream.
func NewGRPCServer(connectors *ConnectorStore, cmdQueue *CommandQueue, authn *ConnectorAuthenticator, sessions *SessionManager) *GRPCServer {
	return &GRPCServer{
		connectors: connectors,
		cmdQueue:   cmdQueue,
		authn:      authn,
		sessions:   sessions,
	}
}

// RegisterWithServer registers the connector service with a gRPC server.
func (s *GRPCServer) RegisterWithServer(srv *grpc.Server) {
	connectorpb.RegisterConnectorServiceServer(srv, s)
}

// Register handles connector registration requests.
func (s *GRPCServer) Register(ctx context.Context, req *connectorpb.RegisterRequest) (*connectorpb.RegisterResponse, error) {
	log.Printf("Connector registration request: cluster=%s", req.GetClusterName())

	// Validate cluster name
	if req.GetClusterName() == "" {
		return &connectorpb.RegisterResponse{
			Success:      false,
			ErrorMessage: "cluster_name is required",
		}, nil
	}

	// Validate connector token against the persistent store and resolve its cluster.
	cluster, tokenID, err := s.authn.Authenticate(ctx, req.GetConnectorToken(), req.GetClusterName())
	if err != nil {
		log.Printf("Connector token rejected for cluster=%s: %v", req.GetClusterName(), err)
		return &connectorpb.RegisterResponse{
			Success:      false,
			ErrorMessage: registrationErrorMessage(err),
		}, nil
	}

	// Generate unique connector ID
	connectorID, err := generateConnectorID()
	if err != nil {
		log.Printf("Failed to generate connector ID: %v", err)
		return nil, status.Errorf(codes.Internal, "failed to generate connector ID")
	}

	// Build connector info from request
	info := &ConnectorInfo{
		ID:                  connectorID,
		ClusterName:         cluster.Name,
		Token:               req.GetConnectorToken(),
		TokenID:             tokenID,
		Capabilities:        req.GetCapabilities(),
		ProtectedNamespaces: req.GetProtectedNamespaces(),
	}

	// Persist the cluster's connected state, then track the connector in memory
	// for live command routing.
	s.markClusterConnected(ctx, cluster, connectorID, info)
	replaced := s.connectors.Register(info)
	log.Printf("Connector registered: id=%s, cluster=%s, capabilities=%v", connectorID, cluster.Name, info.Capabilities)
	for _, old := range replaced {
		moved := s.cmdQueue.Reassign(old, connectorID)
		failed := s.failRunningIfGone(old)
		log.Printf("Connector %s replaces previous connector %s for cluster=%s (%d queued command(s) moved, %d running failed)", connectorID, old, cluster.Name, moved, failed)
	}
	if err := s.recheckToken(ctx, req.GetConnectorToken(), tokenID); err != nil {
		return &connectorpb.RegisterResponse{Success: false, ErrorMessage: registrationErrorMessage(err)}, nil
	}

	return &connectorpb.RegisterResponse{
		Success:     true,
		ConnectorId: connectorID,
	}, nil
}

// recheckToken re-reads the token once the connector is tracked and drops the connector
// if it is no longer valid. A revoke writes the DB before dropping connectors, so
// a revoke racing this Register is seen either by its drop or by this check.
func (s *GRPCServer) recheckToken(ctx context.Context, plaintext, tokenID string) error {
	tok, err := s.authn.store.GetConnectorTokenByHash(ctx, hashConnectorToken(s.authn.pepper, plaintext))
	switch {
	case err != nil:
		err = fmt.Errorf("re-reading connector token: %w", err)
	case tok == nil:
		err = ErrInvalidConnectorToken
	case tok.IsRevoked:
		err = ErrRevokedConnectorToken
	default:
		return nil
	}
	s.connectors.DropByToken(tokenID)
	log.Printf("Connector registration for token %s refused after insert: %v", tokenID, err)
	return err
}

// markClusterConnected updates the persisted cluster record to reflect a freshly
// registered connector. Persistence failures are logged but do not fail registration.
func (s *GRPCServer) markClusterConnected(ctx context.Context, cluster *Cluster, connectorID string, info *ConnectorInfo) {
	now := time.Now().UTC()
	cluster.Status = ConnectorStatusConnected
	cluster.ConnectorID = connectorID
	cluster.LastSeenAt = &now
	if err := s.authn.store.UpdateCluster(ctx, cluster); err != nil {
		log.Printf("Warning: failed to persist cluster %s state: %v", cluster.Name, err)
	}
}

// registrationErrorMessage maps an authentication error to a client-facing message.
func registrationErrorMessage(err error) string {
	switch {
	case errors.Is(err, ErrRevokedConnectorToken):
		return "connector token revoked"
	case errors.Is(err, ErrExpiredConnectorToken):
		return "connector token expired"
	case errors.Is(err, ErrClusterMismatch):
		return "token not valid for requested cluster"
	case errors.Is(err, ErrUserTokenAsConnector):
		return ErrUserTokenAsConnector.Error()
	default:
		return "invalid connector token"
	}
}

// Heartbeat handles connector heartbeat requests.
func (s *GRPCServer) Heartbeat(ctx context.Context, req *connectorpb.HeartbeatRequest) (*connectorpb.HeartbeatResponse, error) {
	log.Printf("Heartbeat from connector: id=%s, status=%s", req.GetConnectorId(), req.GetStatus())

	// Validate connector ID
	if req.GetConnectorId() == "" {
		return nil, status.Error(codes.InvalidArgument, "connector_id is required")
	}

	// Convert protobuf status to string
	connectorStatus := convertConnectorStatus(req.GetStatus())

	// Update heartbeat in store
	if !s.connectors.UpdateHeartbeat(req.GetConnectorId(), connectorStatus) {
		log.Printf("Heartbeat from unknown connector: id=%s", req.GetConnectorId())
		return nil, s.notRegistered(req.GetConnectorId(), codes.NotFound)
	}

	return &connectorpb.HeartbeatResponse{
		Acknowledged:           true,
		NextHeartbeatSeconds:   DefaultHeartbeatInterval,
		DesiredBindingsVersion: s.heartbeatVersion(ctx, req.GetConnectorId()),
	}, nil
}

// GetPendingCommands returns any pending commands for the requesting connector.
func (s *GRPCServer) GetPendingCommands(ctx context.Context, req *connectorpb.GetPendingCommandsRequest) (*connectorpb.GetPendingCommandsResponse, error) {
	connectorID := req.GetConnectorId()
	if connectorID == "" {
		return nil, status.Error(codes.InvalidArgument, "connector_id is required")
	}

	// Verify connector is registered
	if _, exists := s.connectors.Get(connectorID); !exists {
		return nil, s.notRegistered(connectorID, codes.NotFound)
	}

	// Get pending commands for this connector
	pending := s.cmdQueue.GetPendingForConnector(connectorID)

	// Convert to protobuf format
	commands := make([]*connectorpb.CommandRequest, 0, len(pending))
	for _, cmd := range pending {
		// Mark as running so it's not returned again
		s.cmdQueue.MarkRunning(cmd.RequestID)

		commands = append(commands, &connectorpb.CommandRequest{
			RequestId:      cmd.RequestID,
			ConnectorId:    cmd.ConnectorID,
			Command:        cmd.Command,
			Namespace:      cmd.Namespace,
			TimeoutSeconds: cmd.TimeoutSeconds,
			Stdin:          cmd.Stdin,
			Identity:       identityFor(cmd.User),
		})
	}

	if len(commands) > 0 {
		log.Printf("Returning %d pending commands for connector %s", len(commands), connectorID)
	}

	return &connectorpb.GetPendingCommandsResponse{
		Commands: commands,
	}, nil
}

// SubmitCommandResult receives the result of a command execution from a connector.
func (s *GRPCServer) SubmitCommandResult(ctx context.Context, req *connectorpb.SubmitCommandResultRequest) (*connectorpb.SubmitCommandResultResponse, error) {
	requestID := req.GetRequestId()
	if requestID == "" {
		return nil, status.Error(codes.InvalidArgument, "request_id is required")
	}

	log.Printf("Received command result: request_id=%s, exit_code=%d", requestID, req.GetExitCode())

	result := &CommandResult{
		RequestID:     requestID,
		Stdout:        req.GetStdout(),
		Stderr:        req.GetStderr(),
		ExitCode:      req.GetExitCode(),
		ErrorMessage:  req.GetErrorMessage(),
		TimedOut:      req.GetTimedOut(),
		RefusedReason: req.GetRefusedReason(),
	}

	if req.GetErrorMessage() != "" {
		// Command failed to execute
		s.cmdQueue.Fail(requestID, req.GetErrorMessage())
	} else {
		// Command completed (success or non-zero exit)
		s.cmdQueue.Complete(requestID, result)
	}

	return &connectorpb.SubmitCommandResultResponse{
		Success: true,
	}, nil
}

// OpenStream is the persistent bidi channel a connector opens after Register.
func (s *GRPCServer) OpenStream(stream connectorpb.ConnectorService_OpenStreamServer) error {
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	reg := first.GetRegister()
	if reg == nil || reg.GetConnectorId() == "" {
		return status.Error(codes.InvalidArgument, "first message must be StreamRegister")
	}
	if _, ok := s.connectors.Get(reg.GetConnectorId()); !ok {
		return s.notRegistered(reg.GetConnectorId(), codes.NotFound)
	}

	s.sessions.RegisterConnectorStream(reg.GetConnectorId(), stream)
	// A reopened stream is proof of life: do not wait for the next heartbeat.
	s.connectors.UpdateHeartbeat(reg.GetConnectorId(), ConnectorStatusConnected)
	defer s.streamClosed(reg.GetConnectorId(), stream)
	log.Printf("Connector stream opened: id=%s", reg.GetConnectorId())

	for {
		msg, err := stream.Recv()
		if err != nil {
			return err
		}
		s.sessions.Route(msg)
	}
}

// streamClosed unregisters a connector's stream and, if it was still the connector's
// current one, marks the connector disconnected: a dead connector's stream ends long
// before its heartbeat times out.
func (s *GRPCServer) streamClosed(connectorID string, stream streamSender) {
	if !s.sessions.UnregisterConnectorStream(connectorID, stream) {
		return
	}
	if s.connectors.MarkConnectorDisconnected(connectorID) {
		log.Printf("Connector stream closed: id=%s marked disconnected", connectorID)
	} else if s.connectors.WasReplaced(connectorID) {
		s.failRunningIfGone(connectorID)
	}
}

// failRunningIfGone fails the commands still running on a replaced connector once
// it has no open stream, so it cannot report them. A replaced connector with its
// stream open is standing by and finishes them; its stream closing then
// fails what is left. Only running commands remain: Register moved the queued
// ones.
func (s *GRPCServer) failRunningIfGone(connectorID string) int {
	if s.sessions.HasConnectorStream(connectorID) {
		return 0
	}
	n := s.cmdQueue.FailForConnector(connectorID, "connector shut down while the command was running; retry it")
	if n > 0 {
		log.Printf("Replaced connector %s closed its stream: %d running command(s) failed", connectorID, n)
	}
	return n
}

// notRegistered is the answer to a call from an id the store does not hold. An
// id a newer connector replaced gets FailedPrecondition while that newer connector is
// connected, so it stands by instead of re-registering and taking the cluster
// back. Once the newer connector is gone, it gets code like any unknown id, so a
// standing-by connector registers again and the cluster is served.
func (s *GRPCServer) notRegistered(connectorID string, code codes.Code) error {
	if s.connectors.ReplacerConnected(connectorID) {
		return status.Error(codes.FailedPrecondition, "connector replaced by a newer registration for this cluster")
	}
	return status.Error(code, "connector not registered")
}

// generateConnectorID creates a unique identifier for a connector using random bytes.
func generateConnectorID() (string, error) {
	bytes := make([]byte, 8)
	if _, err := rand.Read(bytes); err != nil {
		return "", fmt.Errorf("generating random bytes: %w", err)
	}
	return "connector-" + hex.EncodeToString(bytes), nil
}

// convertConnectorStatus converts protobuf ConnectorStatus to internal status string.
func convertConnectorStatus(status connectorpb.ConnectorStatus) string {
	switch status {
	case connectorpb.ConnectorStatus_CONNECTOR_STATUS_HEALTHY:
		return ConnectorStatusConnected
	case connectorpb.ConnectorStatus_CONNECTOR_STATUS_DEGRADED:
		return ConnectorStatusConnected // Still connected but degraded
	default:
		return ConnectorStatusConnected
	}
}
