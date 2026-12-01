package controlplane

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestNewConnectorStore(t *testing.T) {
	store := NewConnectorStore()
	if store == nil {
		t.Fatal("NewConnectorStore returned nil")
	}

	connectors := store.List()
	if len(connectors) != 0 {
		t.Errorf("expected empty store, got %d connectors", len(connectors))
	}
}

func TestConnectorStore_AddValidToken(t *testing.T) {
	store := NewConnectorStore()

	// Token should not be valid initially
	if store.ValidateToken("test-token") {
		t.Error("token should not be valid before adding")
	}

	// Add token
	store.AddValidToken("test-token")

	// Token should now be valid
	if !store.ValidateToken("test-token") {
		t.Error("token should be valid after adding")
	}

	// Other tokens should still be invalid
	if store.ValidateToken("other-token") {
		t.Error("other tokens should not be valid")
	}
}

func TestConnectorStore_Register(t *testing.T) {
	store := NewConnectorStore()

	info := &ConnectorInfo{
		ID:          "connector-1",
		ClusterName: "test-cluster",
	}

	store.Register(info)

	// Verify connector is registered
	connectors := store.List()
	if len(connectors) != 1 {
		t.Fatalf("expected 1 connector, got %d", len(connectors))
	}

	if connectors[0].ID != "connector-1" {
		t.Errorf("expected connector ID 'connector-1', got %q", connectors[0].ID)
	}

	if connectors[0].Status != ConnectorStatusConnected {
		t.Errorf("expected status %q, got %q", ConnectorStatusConnected, connectors[0].Status)
	}

	if connectors[0].RegisteredAt.IsZero() {
		t.Error("RegisteredAt should be set")
	}

	if connectors[0].LastSeen.IsZero() {
		t.Error("LastSeen should be set")
	}
}

func TestConnectorStore_Get(t *testing.T) {
	store := NewConnectorStore()

	// Get non-existent connector
	_, exists := store.Get("non-existent")
	if exists {
		t.Error("expected false for non-existent connector")
	}

	// Register and get connector
	store.Register(&ConnectorInfo{ID: "connector-1", ClusterName: "test"})

	connector, exists := store.Get("connector-1")
	if !exists {
		t.Fatal("expected connector to exist")
	}

	if connector.ID != "connector-1" {
		t.Errorf("expected ID 'connector-1', got %q", connector.ID)
	}
}

func TestConnectorStore_GetByClusterName(t *testing.T) {
	store := NewConnectorStore()

	// Get non-existent cluster
	_, exists := store.GetByClusterName("non-existent")
	if exists {
		t.Error("expected false for non-existent cluster")
	}

	// Register and get by cluster name
	store.Register(&ConnectorInfo{ID: "connector-1", ClusterName: "production"})

	connector, exists := store.GetByClusterName("production")
	if !exists {
		t.Fatal("expected connector to exist")
	}

	if connector.ClusterName != "production" {
		t.Errorf("expected cluster name 'production', got %q", connector.ClusterName)
	}
}

func TestConnectorStore_UpdateHeartbeat(t *testing.T) {
	store := NewConnectorStore()

	// Update non-existent connector
	if store.UpdateHeartbeat("non-existent", ConnectorStatusConnected) {
		t.Error("expected false for non-existent connector")
	}

	// Register connector
	store.Register(&ConnectorInfo{ID: "connector-1", ClusterName: "test"})

	// Wait a moment so we can detect time change
	time.Sleep(10 * time.Millisecond)

	// Update heartbeat
	if !store.UpdateHeartbeat("connector-1", ConnectorStatusConnected) {
		t.Error("expected true for existing connector")
	}

	// Verify LastSeen was updated
	connector, _ := store.Get("connector-1")
	if time.Since(connector.LastSeen) > 100*time.Millisecond {
		t.Error("LastSeen should be very recent")
	}
}

func TestConnectorStore_MarkDisconnected(t *testing.T) {
	store := NewConnectorStore()

	// Register a connector with old LastSeen time
	info := &ConnectorInfo{
		ID:          "connector-1",
		ClusterName: "test",
	}
	store.Register(info)

	// Manually set LastSeen to old time (simulate 2 minutes ago)
	store.mu.Lock()
	store.connectors["connector-1"].LastSeen = time.Now().Add(-2 * time.Minute)
	store.mu.Unlock()

	// Mark disconnected
	store.MarkDisconnected()

	// Verify connector is now disconnected
	connector, _ := store.Get("connector-1")
	if connector.Status != ConnectorStatusDisconnected {
		t.Errorf("expected status %q, got %q", ConnectorStatusDisconnected, connector.Status)
	}
}

func TestConnectorStore_MarkDisconnected_RecentHeartbeat(t *testing.T) {
	store := NewConnectorStore()

	// Register a connector with recent heartbeat
	store.Register(&ConnectorInfo{ID: "connector-1", ClusterName: "test"})

	// Mark disconnected (should not change status since heartbeat is recent)
	store.MarkDisconnected()

	// Verify connector is still connected
	connector, _ := store.Get("connector-1")
	if connector.Status != ConnectorStatusConnected {
		t.Errorf("expected status %q, got %q", ConnectorStatusConnected, connector.Status)
	}
}

func TestConnectorStore_Remove(t *testing.T) {
	store := NewConnectorStore()

	// Remove non-existent connector
	if store.Remove("non-existent") {
		t.Error("expected false for non-existent connector")
	}

	// Register and remove connector
	store.Register(&ConnectorInfo{ID: "connector-1", ClusterName: "test"})

	if !store.Remove("connector-1") {
		t.Error("expected true for existing connector")
	}

	// Verify connector is removed
	_, exists := store.Get("connector-1")
	if exists {
		t.Error("connector should not exist after removal")
	}
}

func TestConnectorStore_List_ReturnscopyCopies(t *testing.T) {
	store := NewConnectorStore()

	store.Register(&ConnectorInfo{ID: "connector-1", ClusterName: "test"})

	// Get list
	connectors := store.List()

	// Modify the returned slice
	connectors[0].ClusterName = "modified"

	// Original should be unchanged
	connector, _ := store.Get("connector-1")
	if connector.ClusterName == "modified" {
		t.Error("List should return copies, not references")
	}
}

func TestConnectorStore_Concurrent(t *testing.T) {
	store := NewConnectorStore()
	store.AddValidToken("test-token")

	var wg sync.WaitGroup
	numGoroutines := 10
	numOperations := 100

	// Concurrent registrations
	for i := 0; i < numGoroutines; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < numOperations; j++ {
				store.Register(&ConnectorInfo{
					ID:          "connector-" + string(rune(id)) + "-" + string(rune(j)),
					ClusterName: "cluster",
				})
			}
		}(i)
	}

	// Concurrent reads
	for i := 0; i < numGoroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < numOperations; j++ {
				store.List()
				store.ValidateToken("test-token")
			}
		}()
	}

	// Concurrent heartbeat updates
	for i := 0; i < numGoroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < numOperations; j++ {
				store.UpdateHeartbeat("connector-0", ConnectorStatusConnected)
			}
		}()
	}

	wg.Wait()
}

func TestMarkDisconnected_FailsQueuedCommands(t *testing.T) {
	store := NewConnectorStore()
	q := NewCommandQueue()
	store.OnDisconnect = failQueuedOnDisconnect(q)
	store.Register(&ConnectorInfo{ID: "connector-1", ClusterName: "test"})
	id, _ := q.Enqueue("connector-1", "test", "", []string{"get", "pods"}, "default", 30, nil)

	store.mu.Lock()
	store.connectors["connector-1"].LastSeen = time.Now().Add(-2 * time.Minute)
	store.mu.Unlock()
	store.MarkDisconnected()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	res, err := q.WaitForResult(ctx, id)
	if err != nil || res.ErrorMessage != `cluster "test": connector is disconnected` {
		t.Fatalf("res=%v err=%v, want failed result", res, err)
	}
}

// A dropped connector must not keep serving sessions it had open.
func TestDropByToken_ClosesConnectorSessions(t *testing.T) {
	store, sm := NewConnectorStore(), NewSessionManager(10)
	store.OnDisconnect = onConnectorDisconnect(NewCommandQueue(), sm)
	store.Register(&ConnectorInfo{ID: "connector-1", ClusterName: "test", TokenID: "tok-1"})
	sm.RegisterConnectorStream("connector-1", &fakeSender{})
	sess, err := sm.Start("connector-1", "", []string{"logs", "-f", "p"}, "")
	if err != nil {
		t.Fatalf("start: %v", err)
	}

	store.DropByToken("tok-1")

	if _, ok := <-sess.Output; ok {
		t.Error("session output still open after the connector was dropped")
	}
	if _, err := sm.Start("connector-1", "", []string{"logs"}, ""); err != ErrNoConnectorStream {
		t.Errorf("start after drop: err = %v, want ErrNoConnectorStream", err)
	}
}

func TestDropByToken(t *testing.T) {
	tests := []struct {
		name        string
		token       string
		wantDropped []string
		wantLeft    string
	}{
		{"drops only the connectors of that token", "tok-a", []string{"connector-a"}, "connector-b"},
		{"unknown token drops nothing", "tok-x", nil, "connector-a"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := NewConnectorStore()
			var fired []string
			store.OnDisconnect = func(id, cluster string) { fired = append(fired, id+"/"+cluster) }
			store.Register(&ConnectorInfo{ID: "connector-a", ClusterName: "a", TokenID: "tok-a"})
			store.Register(&ConnectorInfo{ID: "connector-b", ClusterName: "b", TokenID: "tok-b"})

			got := store.DropByToken(tt.token)
			if len(got) != len(tt.wantDropped) || (len(got) == 1 && got[0] != tt.wantDropped[0]) {
				t.Fatalf("dropped = %v, want %v", got, tt.wantDropped)
			}
			if len(fired) != len(tt.wantDropped) || (len(fired) == 1 && fired[0] != "connector-a/a") {
				t.Errorf("OnDisconnect fired %v, want one per dropped connector", fired)
			}
			for _, id := range tt.wantDropped {
				if _, ok := store.Get(id); ok {
					t.Errorf("connector %s still in store", id)
				}
			}
			if _, ok := store.Get(tt.wantLeft); !ok {
				t.Errorf("connector %s was dropped, want kept", tt.wantLeft)
			}
		})
	}
}

func TestDropByToken_ClusterListedUntilReRegister(t *testing.T) {
	store := NewConnectorStore()
	store.Register(&ConnectorInfo{ID: "connector-a", ClusterName: "a", TokenID: "tok-a"})
	store.DropByToken("tok-a")
	if got := store.RevokedClusters(); len(got) != 1 || got[0] != "a" {
		t.Fatalf("revoked clusters = %v, want [a]", got)
	}
	store.Register(&ConnectorInfo{ID: "connector-a2", ClusterName: "a", TokenID: "tok-new"})
	if got := store.RevokedClusters(); len(got) != 0 {
		t.Fatalf("revoked clusters after re-register = %v, want none", got)
	}
}
