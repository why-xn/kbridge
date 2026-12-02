package controlplane

import (
	"sync"
	"time"
)

// ConnectorInfo represents a registered connector and its current state.
type ConnectorInfo struct {
	ID          string
	ClusterName string
	Token       string
	// TokenID is the id of the connector token it registered with, so revoking
	// the token can find and drop it.
	TokenID      string
	Status       string
	RegisteredAt time.Time
	LastSeen     time.Time
	// Capabilities the connector advertised at registration, e.g. "impersonation".
	Capabilities []string
	// ProtectedNamespaces are the namespaces its window refuses every command in.
	ProtectedNamespaces []string
	// SyncStatus is the connector's last binding sync report; nil until it reports.
	SyncStatus *SyncStatus
}

// ConnectorStatus constants for connector connection state.
const (
	ConnectorStatusConnected    = "connected"
	ConnectorStatusDisconnected = "disconnected"
)

// DisconnectTimeout is the duration after which a connector without heartbeat is marked disconnected.
const DisconnectTimeout = 60 * time.Second

// replacedTTL is how long a replaced connector id is remembered: longer than the
// connector's 10 minute stand-by, so a standing-by connector is never forgotten (and
// told NotFound, which would make it take the cluster back) while the connector
// that replaced it is healthy; short enough that the map stays small.
const replacedTTL = 15 * time.Minute

// replacedConnector records when a connector id was replaced and for which cluster.
type replacedConnector struct {
	at      time.Time
	cluster string
}

// ConnectorStore manages registered connectors in memory.
type ConnectorStore struct {
	mu         sync.RWMutex
	connectors map[string]*ConnectorInfo
	// validTokens holds pre-configured connector tokens for validation.
	// In production, this would be stored in a database.
	validTokens map[string]bool
	// revoked maps clusters whose connector was dropped by token revocation to
	// that connector's last heartbeat, so the clusters list shows them
	// disconnected, and why, until a connector registers again.
	revoked map[string]time.Time
	// replaced holds ids a newer registration for the same cluster replaced,
	// with when and for which cluster, so their late calls are refused instead
	// of re-registering while the replacing connector is connected.
	replaced map[string]replacedConnector
	// OnDisconnect, when set, is called (outside the lock) for each connector
	// marked disconnected or dropped, so queued commands can fail fast.
	OnDisconnect func(connectorID, clusterName string)
}

// NewConnectorStore creates a new connector store.
func NewConnectorStore() *ConnectorStore {
	return &ConnectorStore{
		connectors:  make(map[string]*ConnectorInfo),
		validTokens: make(map[string]bool),
		revoked:     make(map[string]time.Time),
		replaced:    make(map[string]replacedConnector),
	}
}

// AddValidToken adds a token that connectors can use to register.
func (s *ConnectorStore) AddValidToken(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.validTokens[token] = true
}

// ValidateToken checks if the provided token is valid for connector registration.
func (s *ConnectorStore) ValidateToken(token string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.validTokens[token]
}

// Register adds or updates a connector in the store. A cluster is served by its
// most recently registered connector: any other connector registered for the same
// cluster (e.g. the pod a rollout just replaced) is dropped so requests are
// never routed to it. Their IDs are returned for logging and remembered for
// replacedTTL (see WasReplaced).
func (s *ConnectorStore) Register(info *ConnectorInfo) (replaced []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	s.evictReplaced(now)
	for id, connector := range s.connectors {
		if id != info.ID && connector.ClusterName == info.ClusterName {
			delete(s.connectors, id)
			s.replaced[id] = replacedConnector{at: now, cluster: connector.ClusterName}
			replaced = append(replaced, id)
		}
	}
	delete(s.revoked, info.ClusterName)
	info.RegisteredAt = time.Now()
	info.LastSeen = time.Now()
	info.Status = ConnectorStatusConnected
	s.connectors[info.ID] = info
	return replaced
}

// evictReplaced forgets replaced ids older than replacedTTL; call with the lock.
func (s *ConnectorStore) evictReplaced(now time.Time) {
	for id, r := range s.replaced {
		if now.Sub(r.at) > replacedTTL {
			delete(s.replaced, id)
		}
	}
}

// WasReplaced reports whether a newer registration for the same cluster
// replaced this connector id within the last replacedTTL.
func (s *ConnectorStore) WasReplaced(connectorID string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.replaced[connectorID]
	return ok
}

// ReplacerConnected reports whether connectorID was replaced and its cluster is
// now served by a connected connector. When the replacing connector is gone, a
// replaced connector standing by may take the cluster back.
func (s *ConnectorStore) ReplacerConnected(connectorID string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r, ok := s.replaced[connectorID]
	if !ok {
		return false
	}
	for _, connector := range s.connectors {
		if connector.ClusterName == r.cluster && connector.Status == ConnectorStatusConnected {
			return true
		}
	}
	return false
}

// UpdateHeartbeat updates the last seen timestamp for a connector.
func (s *ConnectorStore) UpdateHeartbeat(connectorID string, status string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	connector, exists := s.connectors[connectorID]
	if !exists {
		return false
	}

	connector.LastSeen = time.Now()
	connector.Status = status
	return true
}

// Get retrieves a connector by ID.
func (s *ConnectorStore) Get(connectorID string) (*ConnectorInfo, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	connector, exists := s.connectors[connectorID]
	if !exists {
		return nil, false
	}

	// Return a copy to avoid race conditions
	copy := *connector
	return &copy, true
}

// GetByClusterName retrieves a connector by cluster name.
func (s *ConnectorStore) GetByClusterName(clusterName string) (*ConnectorInfo, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	for _, connector := range s.connectors {
		if connector.ClusterName == clusterName {
			copy := *connector
			return &copy, true
		}
	}
	return nil, false
}

// List returns all registered connectors.
func (s *ConnectorStore) List() []*ConnectorInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()

	result := make([]*ConnectorInfo, 0, len(s.connectors))
	for _, connector := range s.connectors {
		copy := *connector
		result = append(result, &copy)
	}
	return result
}

// MarkDisconnected marks connectors without recent heartbeats as disconnected.
func (s *ConnectorStore) MarkDisconnected() {
	var dropped []*ConnectorInfo
	s.mu.Lock()
	cutoff := time.Now().Add(-DisconnectTimeout)
	for _, connector := range s.connectors {
		if connector.Status == ConnectorStatusConnected && connector.LastSeen.Before(cutoff) {
			connector.Status = ConnectorStatusDisconnected
			dropped = append(dropped, connector)
		}
	}
	s.mu.Unlock()
	s.notifyDisconnected(dropped)
}

// MarkConnectorDisconnected marks one connected connector disconnected now, without
// waiting for DisconnectTimeout, and reports whether it did. A later
// heartbeat marks it connected again.
func (s *ConnectorStore) MarkConnectorDisconnected(connectorID string) bool {
	s.mu.Lock()
	connector, ok := s.connectors[connectorID]
	ok = ok && connector.Status == ConnectorStatusConnected
	if ok {
		connector.Status = ConnectorStatusDisconnected
	}
	s.mu.Unlock()
	if ok {
		s.notifyDisconnected([]*ConnectorInfo{connector})
	}
	return ok
}

// DropByToken removes every connector registered with the given connector token and
// returns their ids. Their next call gets NotFound, so they re-register and
// are refused if the token is revoked.
func (s *ConnectorStore) DropByToken(tokenID string) []string {
	var dropped []*ConnectorInfo
	var ids []string
	s.mu.Lock()
	for id, connector := range s.connectors {
		if connector.TokenID == tokenID {
			delete(s.connectors, id)
			s.revoked[connector.ClusterName] = connector.LastSeen
			dropped = append(dropped, connector)
			ids = append(ids, id)
		}
	}
	s.mu.Unlock()
	s.notifyDisconnected(dropped)
	return ids
}

// RevokedClusters lists clusters whose connector was dropped by DropByToken and
// has not registered again.
func (s *ConnectorStore) RevokedClusters() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	names := make([]string, 0, len(s.revoked))
	for name := range s.revoked {
		names = append(names, name)
	}
	return names
}

// RevokedHeartbeat is the last heartbeat of the connector a token revocation
// dropped from cluster, and whether one was dropped and none registered since.
func (s *ConnectorStore) RevokedHeartbeat(cluster string) (time.Time, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	t, ok := s.revoked[cluster]
	return t, ok
}

// notifyDisconnected fires OnDisconnect for each connector; call without the lock.
func (s *ConnectorStore) notifyDisconnected(connectors []*ConnectorInfo) {
	if s.OnDisconnect == nil {
		return
	}
	for _, a := range connectors {
		s.OnDisconnect(a.ID, a.ClusterName)
	}
}

// Remove removes a connector from the store.
func (s *ConnectorStore) Remove(connectorID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, exists := s.connectors[connectorID]; exists {
		delete(s.connectors, connectorID)
		return true
	}
	return false
}
