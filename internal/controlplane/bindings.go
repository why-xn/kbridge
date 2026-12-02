package controlplane

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/gin-gonic/gin"
	"github.com/why-xn/kbridge/api/proto/connectorpb"
	"github.com/why-xn/kbridge/internal/policy"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// noPolicyVersion is the bindings version served when no RBAC policy is loaded.
const noPolicyVersion = "none"

// Limits on the untrusted error strings a connector reports.
const (
	maxSyncErrors     = 50
	maxSyncErrorBytes = 500
)

// Sync states shown to admins.
const (
	SyncStateInSync     = "in sync"
	SyncStateDrift      = "drift"
	SyncStateUnreported = "unreported"
)

// SyncStatus is a connector's last binding reconcile report.
type SyncStatus struct {
	Version    string
	InSync     bool
	Errors     []string
	ReportedAt time.Time
}

// SetSyncStatus records a connector's sync report; false if the connector is unknown.
func (s *ConnectorStore) SetSyncStatus(connectorID string, st SyncStatus) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	connector, ok := s.connectors[connectorID]
	if !ok {
		return false
	}
	connector.SyncStatus = &st // replaced whole, never mutated, so shallow copies stay safe
	return true
}

// desiredFor lists users from the store, then asks the policy.
func (s *GRPCServer) desiredFor(ctx context.Context, cluster string) ([]DesiredBinding, string, error) {
	return desiredBindingsFor(ctx, s.authn.store, s.policy, cluster)
}

// desiredBindingsFor computes the bindings cluster should carry for the
// store's active users. Inactive users are left out so they lose access.
func desiredBindingsFor(ctx context.Context, store Store, policy *PolicyEngine, cluster string) ([]DesiredBinding, string, error) {
	if policy == nil {
		return []DesiredBinding{}, noPolicyVersion, nil
	}
	emails, err := activeEmails(ctx, store)
	if err != nil {
		return nil, "", err
	}
	grants, err := grantHolders(ctx, store, time.Now())
	if err != nil {
		return nil, "", fmt.Errorf("listing grants: %w", err)
	}
	b := policy.DesiredBindings(cluster, emails, grants)
	return b, BindingsVersion(b), nil
}

func activeEmails(ctx context.Context, store Store) ([]string, error) {
	users, err := store.ListUsers(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing users: %w", err)
	}
	emails := make([]string, 0, len(users))
	for _, u := range users {
		if u.IsActive {
			emails = append(emails, u.Email)
		}
	}
	return emails, nil
}

// grantHolders lists the approved grants once and answers, per binding, who
// holds one that covers it right now. Expiry needs no event: the answer, and
// so the bindings version, changes at the next heartbeat.
func grantHolders(ctx context.Context, store Store, now time.Time) (policy.GrantLookup, error) {
	grants, err := store.ListGrants(ctx, GrantFilter{Status: string(GrantStatusApproved), ExpiresAfter: now})
	if err != nil {
		return nil, err
	}
	return func(cluster, namespace string) []string {
		var holders []string
		for _, g := range grants {
			if g.Covers(AccessRequest{Cluster: cluster, Namespace: namespace}, now) {
				holders = append(holders, g.Subject)
			}
		}
		return holders
	}, nil
}

// heartbeatVersion is the desired version for a connector, or "" when it cannot
// be computed; a heartbeat never fails over it.
func (s *GRPCServer) heartbeatVersion(ctx context.Context, connectorID string) string {
	connector, ok := s.connectors.Get(connectorID)
	if !ok {
		return ""
	}
	_, version, err := s.desiredFor(ctx, connector.ClusterName)
	if err != nil {
		log.Printf("computing desired bindings for cluster=%s: %v", connector.ClusterName, err)
	}
	return version
}

// callingConnector resolves the connector an RPC comes from. The connector ID issued at
// Register is the connector's credential, so an unknown ID is refused.
func (s *GRPCServer) callingConnector(connectorID string) (*ConnectorInfo, error) {
	if connectorID == "" {
		return nil, status.Error(codes.InvalidArgument, "connector_id is required")
	}
	connector, ok := s.connectors.Get(connectorID)
	if !ok {
		return nil, s.notRegistered(connectorID, codes.PermissionDenied)
	}
	return connector, nil
}

// GetDesiredBindings returns the bindings for the calling connector's own cluster.
func (s *GRPCServer) GetDesiredBindings(ctx context.Context, req *connectorpb.GetDesiredBindingsRequest) (*connectorpb.GetDesiredBindingsResponse, error) {
	connector, err := s.callingConnector(req.GetConnectorId())
	if err != nil {
		return nil, err
	}
	bindings, version, err := s.desiredFor(ctx, connector.ClusterName)
	if err != nil {
		log.Printf("computing desired bindings for cluster=%s: %v", connector.ClusterName, err)
		return nil, status.Error(codes.Internal, "computing desired bindings")
	}
	return &connectorpb.GetDesiredBindingsResponse{Version: version, Bindings: toProtoBindings(bindings)}, nil
}

func toProtoBindings(bindings []DesiredBinding) []*connectorpb.DesiredBinding {
	out := make([]*connectorpb.DesiredBinding, 0, len(bindings))
	for _, b := range bindings {
		out = append(out, &connectorpb.DesiredBinding{
			Name: b.Name, Namespace: b.Namespace, ClusterRole: b.ClusterRole, Users: b.Users,
		})
	}
	return out
}

// ReportBindingSync records the calling connector's last reconcile outcome.
func (s *GRPCServer) ReportBindingSync(ctx context.Context, req *connectorpb.ReportBindingSyncRequest) (*connectorpb.ReportBindingSyncResponse, error) {
	if _, err := s.callingConnector(req.GetConnectorId()); err != nil {
		return nil, err
	}
	st := SyncStatus{
		Version:    sanitizeConnectorString(req.GetVersion()),
		InSync:     req.GetInSync(),
		Errors:     capSyncErrors(req.GetErrors()),
		ReportedAt: time.Now().UTC(),
	}
	if !s.connectors.SetSyncStatus(req.GetConnectorId(), st) {
		return nil, s.notRegistered(req.GetConnectorId(), codes.PermissionDenied)
	}
	return &connectorpb.ReportBindingSyncResponse{}, nil
}

// capSyncErrors bounds the connector's untrusted error list before it is stored.
func capSyncErrors(errs []string) []string {
	if len(errs) > maxSyncErrors {
		errs = errs[:maxSyncErrors]
	}
	out := make([]string, 0, len(errs))
	for _, e := range errs {
		out = append(out, sanitizeConnectorString(e))
	}
	return out
}

// sanitizeConnectorString drops control characters (no terminal escapes reach an
// admin's screen) and truncates to maxSyncErrorBytes on a UTF-8 boundary.
func sanitizeConnectorString(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	if len(s) > maxSyncErrorBytes {
		s = strings.ToValidUTF8(s[:maxSyncErrorBytes], "")
	}
	return s
}

// syncState says whether a cluster's last report matches the desired version.
func syncState(st *SyncStatus, desired string) string {
	switch {
	case st == nil:
		return SyncStateUnreported
	case st.InSync && st.Version == desired:
		return SyncStateInSync
	default:
		return SyncStateDrift
	}
}

// rbacClusterStatus is one cluster's row in the admin RBAC sync status.
type rbacClusterStatus struct {
	Cluster        string     `json:"cluster"`
	Version        string     `json:"version,omitempty"`
	DesiredVersion string     `json:"desired_version"`
	State          string     `json:"state"`
	Errors         []string   `json:"errors,omitempty"`
	ReportedAt     *time.Time `json:"reported_at,omitempty"`
}

// handleRBACStatus lists each connected cluster's binding sync state.
func (s *HTTPServer) handleRBACStatus(c *gin.Context) {
	connectors := s.connectorStore.List()
	sort.Slice(connectors, func(i, j int) bool { return connectors[i].ClusterName < connectors[j].ClusterName })
	out := make([]rbacClusterStatus, 0, len(connectors))
	for _, a := range connectors {
		row, err := s.rbacStatusFor(c.Request.Context(), a)
		if err != nil {
			log.Printf("rbac status for cluster=%s: %v", a.ClusterName, err)
			respondError(c, http.StatusInternalServerError, KindUnavailable, "internal error")
			return
		}
		out = append(out, row)
	}
	c.JSON(http.StatusOK, gin.H{"clusters": out})
}

func (s *HTTPServer) rbacStatusFor(ctx context.Context, a *ConnectorInfo) (rbacClusterStatus, error) {
	_, desired, err := desiredBindingsFor(ctx, s.adminHandlers.store, s.policy, a.ClusterName)
	if err != nil {
		return rbacClusterStatus{}, err
	}
	row := rbacClusterStatus{Cluster: a.ClusterName, DesiredVersion: desired, State: syncState(a.SyncStatus, desired)}
	if st := a.SyncStatus; st != nil {
		row.Version, row.Errors, row.ReportedAt = st.Version, st.Errors, &st.ReportedAt
	}
	return row, nil
}
