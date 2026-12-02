package controlplane

import (
	"context"
	"log"
	"time"
)

// Audit status values for a recorded command.
const (
	AuditStatusSuccess  = "success"
	AuditStatusFailed   = "failed"
	AuditStatusDenied   = "denied"  // the policy refused the user
	AuditStatusRefused  = "refused" // kbridge runs it for nobody: a flag, verb or path it refuses
	AuditStatusTimeout  = "timeout"
	AuditStatusCanceled = "canceled"
	// AuditStatusBlocked marks a command a guardrail rejected: the user's role
	// granted it, but a guardrail blocked it or demanded a missing reason.
	AuditStatusBlocked = "blocked"

	// Grant lifecycle events. They share the audit log with commands so that
	// "who asked for production, and who let them in" is answerable from one
	// place alongside what they then ran.
	AuditStatusGrantRequested = "grant-requested"
	AuditStatusGrantApproved  = "grant-approved"
	AuditStatusGrantDenied    = "grant-denied"
	AuditStatusGrantRevoked   = "grant-revoked"
)

// auditStatuses are the status filter's values; "" filters nothing.
var auditStatuses = map[string]bool{"": true, AuditStatusSuccess: true, AuditStatusFailed: true,
	AuditStatusDenied: true, AuditStatusRefused: true, AuditStatusTimeout: true, AuditStatusCanceled: true,
	AuditStatusBlocked: true, AuditStatusGrantRequested: true, AuditStatusGrantApproved: true,
	AuditStatusGrantDenied: true, AuditStatusGrantRevoked: true}

// auditWriteTimeout bounds how long an audit insert may take.
const auditWriteTimeout = 5 * time.Second

// AuditRecorder persists audit log entries. Recording never blocks on the
// caller's request context and never fails the caller: write errors are logged.
type AuditRecorder struct {
	store Store
}

// NewAuditRecorder creates an AuditRecorder backed by the given store.
func NewAuditRecorder(store Store) *AuditRecorder {
	return &AuditRecorder{store: store}
}

// Record persists a single audit entry. It uses a background context so a
// cancelled request still produces an audit trail.
func (r *AuditRecorder) Record(entry *AuditLog) {
	ctx, cancel := context.WithTimeout(context.Background(), auditWriteTimeout)
	defer cancel()
	if err := r.store.CreateAuditLog(ctx, entry); err != nil {
		log.Printf("audit: failed to record %q on %s by %s: %v",
			entry.Command, entry.ClusterName, entry.UserEmail, err)
	}
}
