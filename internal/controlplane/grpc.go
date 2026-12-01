package controlplane

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/why-xn/kbridge/api/proto/agentpb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/status"
)

// DefaultHeartbeatInterval is the default interval between heartbeats in seconds.
const DefaultHeartbeatInterval = 30

// agentKeepalive makes a vanished agent's stream end within about 10s. A pod
// that dies has its TCP connection closed by the kernel, but a node that
// disappears closes nothing, and without pings the stream would only be
// noticed dead at the 60s heartbeat timeout. MinTime matches Time so agent
// pings at that rate are not rejected as abuse.
var agentKeepalive = []grpc.ServerOption{
	grpc.KeepaliveParams(keepalive.ServerParameters{Time: 5 * time.Second, Timeout: 5 * time.Second}),
	grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: 5 * time.Second, PermitWithoutStream: true}),
}

// GRPCServer handles gRPC requests from agents.
type GRPCServer struct {
	agentpb.UnimplementedAgentServiceServer
	agents   *AgentStore
	cmdQueue *CommandQueue
	authn    *AgentAuthenticator
	sessions *SessionManager
	// policy computes desired cluster bindings; nil means no policy is loaded.
	policy *PolicyEngine
}

// NewGRPCServer creates a new gRPC server. agents tracks live agent state for
// command routing; authn validates registration tokens against the persistent
// store and resolves their bound cluster. sessions manages bidi streaming
// sessions for agents that have opened a persistent stream.
func NewGRPCServer(agents *AgentStore, cmdQueue *CommandQueue, authn *AgentAuthenticator, sessions *SessionManager) *GRPCServer {
	return &GRPCServer{
		agents:   agents,
		cmdQueue: cmdQueue,
		authn:    authn,
		sessions: sessions,
	}
}

// RegisterWithServer registers the agent service with a gRPC server.
func (s *GRPCServer) RegisterWithServer(srv *grpc.Server) {
	agentpb.RegisterAgentServiceServer(srv, s)
}

// Register handles agent registration requests.
func (s *GRPCServer) Register(ctx context.Context, req *agentpb.RegisterRequest) (*agentpb.RegisterResponse, error) {
	log.Printf("Agent registration request: cluster=%s", req.GetClusterName())

	// Validate cluster name
	if req.GetClusterName() == "" {
		return &agentpb.RegisterResponse{
			Success:      false,
			ErrorMessage: "cluster_name is required",
		}, nil
	}

	// Validate agent token against the persistent store and resolve its cluster.
	cluster, tokenID, err := s.authn.Authenticate(ctx, req.GetAgentToken(), req.GetClusterName())
	if err != nil {
		log.Printf("Agent token rejected for cluster=%s: %v", req.GetClusterName(), err)
		return &agentpb.RegisterResponse{
			Success:      false,
			ErrorMessage: registrationErrorMessage(err),
		}, nil
	}

	// Generate unique agent ID
	agentID, err := generateAgentID()
	if err != nil {
		log.Printf("Failed to generate agent ID: %v", err)
		return nil, status.Errorf(codes.Internal, "failed to generate agent ID")
	}

	// Build agent info from request
	info := &AgentInfo{
		ID:          agentID,
		ClusterName: cluster.Name,
		Token:       req.GetAgentToken(),
		TokenID:     tokenID,
		Capabilities: req.GetCapabilities(),
	}

	// Persist the cluster's connected state, then track the agent in memory
	// for live command routing.
	s.markClusterConnected(ctx, cluster, agentID, info)
	replaced := s.agents.Register(info)
	log.Printf("Agent registered: id=%s, cluster=%s, capabilities=%v", agentID, cluster.Name, info.Capabilities)
	for _, old := range replaced {
		moved := s.cmdQueue.Reassign(old, agentID)
		failed := s.failRunningIfGone(old)
		log.Printf("Agent %s replaces previous agent %s for cluster=%s (%d queued command(s) moved, %d running failed)", agentID, old, cluster.Name, moved, failed)
	}
	if err := s.recheckToken(ctx, req.GetAgentToken(), tokenID); err != nil {
		return &agentpb.RegisterResponse{Success: false, ErrorMessage: registrationErrorMessage(err)}, nil
	}

	return &agentpb.RegisterResponse{
		Success: true,
		AgentId: agentID,
	}, nil
}

// recheckToken re-reads the token once the agent is tracked and drops the agent
// if it is no longer valid. A revoke writes the DB before dropping agents, so
// a revoke racing this Register is seen either by its drop or by this check.
func (s *GRPCServer) recheckToken(ctx context.Context, plaintext, tokenID string) error {
	tok, err := s.authn.store.GetAgentTokenByHash(ctx, hashAgentToken(s.authn.pepper, plaintext))
	switch {
	case err != nil:
		err = fmt.Errorf("re-reading agent token: %w", err)
	case tok == nil:
		err = ErrInvalidAgentToken
	case tok.IsRevoked:
		err = ErrRevokedAgentToken
	default:
		return nil
	}
	s.agents.DropByToken(tokenID)
	log.Printf("Agent registration for token %s refused after insert: %v", tokenID, err)
	return err
}

// markClusterConnected updates the persisted cluster record to reflect a freshly
// registered agent. Persistence failures are logged but do not fail registration.
func (s *GRPCServer) markClusterConnected(ctx context.Context, cluster *Cluster, agentID string, info *AgentInfo) {
	now := time.Now().UTC()
	cluster.Status = AgentStatusConnected
	cluster.AgentID = agentID
	cluster.LastSeenAt = &now
	if err := s.authn.store.UpdateCluster(ctx, cluster); err != nil {
		log.Printf("Warning: failed to persist cluster %s state: %v", cluster.Name, err)
	}
}

// registrationErrorMessage maps an authentication error to a client-facing message.
func registrationErrorMessage(err error) string {
	switch {
	case errors.Is(err, ErrRevokedAgentToken):
		return "agent token revoked"
	case errors.Is(err, ErrExpiredAgentToken):
		return "agent token expired"
	case errors.Is(err, ErrClusterMismatch):
		return "token not valid for requested cluster"
	case errors.Is(err, ErrUserTokenAsAgent):
		return ErrUserTokenAsAgent.Error()
	default:
		return "invalid agent token"
	}
}

// Heartbeat handles agent heartbeat requests.
func (s *GRPCServer) Heartbeat(ctx context.Context, req *agentpb.HeartbeatRequest) (*agentpb.HeartbeatResponse, error) {
	log.Printf("Heartbeat from agent: id=%s, status=%s", req.GetAgentId(), req.GetStatus())

	// Validate agent ID
	if req.GetAgentId() == "" {
		return nil, status.Error(codes.InvalidArgument, "agent_id is required")
	}

	// Convert protobuf status to string
	agentStatus := convertAgentStatus(req.GetStatus())

	// Update heartbeat in store
	if !s.agents.UpdateHeartbeat(req.GetAgentId(), agentStatus) {
		log.Printf("Heartbeat from unknown agent: id=%s", req.GetAgentId())
		return nil, s.notRegistered(req.GetAgentId(), codes.NotFound)
	}

	return &agentpb.HeartbeatResponse{
		Acknowledged:           true,
		NextHeartbeatSeconds:   DefaultHeartbeatInterval,
		DesiredBindingsVersion: s.heartbeatVersion(ctx, req.GetAgentId()),
	}, nil
}

// GetPendingCommands returns any pending commands for the requesting agent.
func (s *GRPCServer) GetPendingCommands(ctx context.Context, req *agentpb.GetPendingCommandsRequest) (*agentpb.GetPendingCommandsResponse, error) {
	agentID := req.GetAgentId()
	if agentID == "" {
		return nil, status.Error(codes.InvalidArgument, "agent_id is required")
	}

	// Verify agent is registered
	if _, exists := s.agents.Get(agentID); !exists {
		return nil, s.notRegistered(agentID, codes.NotFound)
	}

	// Get pending commands for this agent
	pending := s.cmdQueue.GetPendingForAgent(agentID)

	// Convert to protobuf format
	commands := make([]*agentpb.CommandRequest, 0, len(pending))
	for _, cmd := range pending {
		// Mark as running so it's not returned again
		s.cmdQueue.MarkRunning(cmd.RequestID)

		commands = append(commands, &agentpb.CommandRequest{
			RequestId:      cmd.RequestID,
			AgentId:        cmd.AgentID,
			Command:        cmd.Command,
			Namespace:      cmd.Namespace,
			TimeoutSeconds: cmd.TimeoutSeconds,
			Stdin:          cmd.Stdin,
			Identity:       identityFor(cmd.User),
		})
	}

	if len(commands) > 0 {
		log.Printf("Returning %d pending commands for agent %s", len(commands), agentID)
	}

	return &agentpb.GetPendingCommandsResponse{
		Commands: commands,
	}, nil
}

// SubmitCommandResult receives the result of a command execution from an agent.
func (s *GRPCServer) SubmitCommandResult(ctx context.Context, req *agentpb.SubmitCommandResultRequest) (*agentpb.SubmitCommandResultResponse, error) {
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

	return &agentpb.SubmitCommandResultResponse{
		Success: true,
	}, nil
}

// OpenStream is the persistent bidi channel an agent opens after Register.
func (s *GRPCServer) OpenStream(stream agentpb.AgentService_OpenStreamServer) error {
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	reg := first.GetRegister()
	if reg == nil || reg.GetAgentId() == "" {
		return status.Error(codes.InvalidArgument, "first message must be StreamRegister")
	}
	if _, ok := s.agents.Get(reg.GetAgentId()); !ok {
		return s.notRegistered(reg.GetAgentId(), codes.NotFound)
	}

	s.sessions.RegisterAgentStream(reg.GetAgentId(), stream)
	// A reopened stream is proof of life: do not wait for the next heartbeat.
	s.agents.UpdateHeartbeat(reg.GetAgentId(), AgentStatusConnected)
	defer s.streamClosed(reg.GetAgentId(), stream)
	log.Printf("Agent stream opened: id=%s", reg.GetAgentId())

	for {
		msg, err := stream.Recv()
		if err != nil {
			return err
		}
		s.sessions.Route(msg)
	}
}

// streamClosed unregisters an agent's stream and, if it was still the agent's
// current one, marks the agent disconnected: a dead agent's stream ends long
// before its heartbeat times out.
func (s *GRPCServer) streamClosed(agentID string, stream streamSender) {
	if !s.sessions.UnregisterAgentStream(agentID, stream) {
		return
	}
	if s.agents.MarkAgentDisconnected(agentID) {
		log.Printf("Agent stream closed: id=%s marked disconnected", agentID)
	} else if s.agents.WasReplaced(agentID) {
		s.failRunningIfGone(agentID)
	}
}

// failRunningIfGone fails the commands still running on a replaced agent once
// it has no open stream, so it cannot report them. A replaced agent with its
// stream open is standing by and finishes them; its stream closing then
// fails what is left. Only running commands remain: Register moved the queued
// ones.
func (s *GRPCServer) failRunningIfGone(agentID string) int {
	if s.sessions.HasAgentStream(agentID) {
		return 0
	}
	n := s.cmdQueue.FailForAgent(agentID, "agent shut down while the command was running; retry it")
	if n > 0 {
		log.Printf("Replaced agent %s closed its stream: %d running command(s) failed", agentID, n)
	}
	return n
}

// notRegistered is the answer to a call from an id the store does not hold. An
// id a newer agent replaced gets FailedPrecondition while that newer agent is
// connected, so it stands by instead of re-registering and taking the cluster
// back. Once the newer agent is gone, it gets code like any unknown id, so a
// standing-by agent registers again and the cluster is served.
func (s *GRPCServer) notRegistered(agentID string, code codes.Code) error {
	if s.agents.ReplacerConnected(agentID) {
		return status.Error(codes.FailedPrecondition, "agent replaced by a newer registration for this cluster")
	}
	return status.Error(code, "agent not registered")
}

// generateAgentID creates a unique identifier for an agent using random bytes.
func generateAgentID() (string, error) {
	bytes := make([]byte, 8)
	if _, err := rand.Read(bytes); err != nil {
		return "", fmt.Errorf("generating random bytes: %w", err)
	}
	return "agent-" + hex.EncodeToString(bytes), nil
}

// convertAgentStatus converts protobuf AgentStatus to internal status string.
func convertAgentStatus(status agentpb.AgentStatus) string {
	switch status {
	case agentpb.AgentStatus_AGENT_STATUS_HEALTHY:
		return AgentStatusConnected
	case agentpb.AgentStatus_AGENT_STATUS_DEGRADED:
		return AgentStatusConnected // Still connected but degraded
	default:
		return AgentStatusConnected
	}
}
