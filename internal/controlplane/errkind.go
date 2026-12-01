package controlplane

import "github.com/gin-gonic/gin"

// Why a request or command did not run to its own end. The CLI maps each kind
// to an exit code, so the values are a contract: never rename one.
const (
	KindUsage              = "usage"
	KindUnauthenticated    = "unauthenticated"
	KindDenied             = "denied"
	KindRefused            = "refused"
	KindClusterUnavailable = "cluster_unavailable"
	KindTimeout            = "timeout"
	KindUnavailable        = "unavailable"
)

// errorKindTrailer carries the kind beside errorTrailer when a stream fails after its 200.
const errorKindTrailer = "X-Kbridge-Error-Kind"

// respondError answers status with {"error": msg, "kind": kind}.
func respondError(c *gin.Context, status int, kind, msg string) {
	c.JSON(status, gin.H{"error": msg, "kind": kind})
}
