package controlplane

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/go-playground/validator/v10"
)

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

// respondError answers status with {"error": msg, "kind": kind}. Every error
// the API answers goes through it, so every one carries a kind.
func respondError(c *gin.Context, status int, kind, msg string) {
	c.JSON(status, gin.H{"error": msg, "kind": kind})
}

// bindJSON reads the request body into req, or answers 400 saying what is
// wrong with it and returns false.
func bindJSON(c *gin.Context, req any) bool {
	if err := c.ShouldBindJSON(req); err != nil {
		respondError(c, http.StatusBadRequest, KindUsage, requestError(err, req))
		return false
	}
	return true
}

// requestError says what is wrong with a request body, naming the JSON field.
func requestError(err error, req any) string {
	var missing validator.ValidationErrors
	var wrongType *json.UnmarshalTypeError
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		return "invalid request: http: request body too large"
	case errors.As(err, &missing) && len(missing) > 0:
		return fmt.Sprintf("invalid request: %s is required", jsonName(req, missing[0].StructField()))
	case errors.As(err, &wrongType):
		return fmt.Sprintf("invalid request: %s must be a %s", wrongType.Field, wrongType.Type)
	case errors.Is(err, io.EOF):
		return "invalid request: the body is empty; send a JSON object"
	}
	return "invalid request: the body is not a JSON object"
}

// jsonName is the JSON name of req's field, as the API documents it.
func jsonName(req any, field string) string {
	t := reflect.TypeOf(req)
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if f, ok := t.FieldByName(field); ok {
		if name, _, _ := strings.Cut(f.Tag.Get("json"), ","); name != "" {
			return name
		}
	}
	return field
}
