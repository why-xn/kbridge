package controlplane

import (
	"net/http"
	"slices"

	"github.com/gin-gonic/gin"
	"github.com/why-xn/kbridge/api/proto/connectorpb"
)

// capImpersonation is advertised by connectors that run each command as the requesting user.
const capImpersonation = "impersonation"

// impersonatedUser is the Kubernetes user the connector runs a command as. An
// unknown caller maps to "" so the connector refuses rather than impersonating "kbridge:".
func impersonatedUser(email string) string {
	if email == "" {
		return ""
	}
	return "kbridge:" + email
}

// identityFor builds the identity sent with every command, stream and port-forward.
func identityFor(email string) *connectorpb.Identity {
	return &connectorpb.Identity{User: impersonatedUser(email)}
}

// connectorSupports reports whether the connector advertised the capability at registration.
func connectorSupports(a *ConnectorInfo, cap string) bool {
	return slices.Contains(a.Capabilities, cap)
}

// requireImpersonation writes a 503 and returns false when the cluster's connector
// would run the command as itself rather than as the requesting user.
func requireImpersonation(c *gin.Context, a *ConnectorInfo) bool {
	if connectorSupports(a, capImpersonation) {
		return true
	}
	respondError(c, http.StatusServiceUnavailable, KindClusterUnavailable,
		"connector does not support impersonation: upgrade the connector for cluster "+a.ClusterName)
	return false
}
