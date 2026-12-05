package faults

import "net/http"

// Category says how a caller should react to an error. The values are stable
// strings, so they read well in logs and JSON.
type Category string

// The error categories. Each category maps to one HTTP status, see
// [Category.HTTPStatus].
const (
	// Internal is an unexpected failure, usually a bug. Unknown errors are
	// Internal. HTTP 500.
	Internal Category = "internal"
	// Retryable is a transient failure; the same operation may succeed if
	// retried later, for example a timeout or an unavailable upstream.
	// HTTP 503.
	Retryable Category = "retryable"
	// Permanent is a failure that retrying will not fix and that is not
	// better described by another category. HTTP 500.
	Permanent Category = "permanent"
	// Auth means credentials are missing, invalid or expired. HTTP 401.
	Auth Category = "auth"
	// Limit means a rate limit, quota or resource bound was reached. Retry
	// only after the limit resets. HTTP 429.
	Limit Category = "limit"
	// Policy means the caller is authenticated but a policy denies the
	// operation. HTTP 403.
	Policy Category = "policy"
	// Invalid means the input is malformed or fails validation. HTTP 400.
	Invalid Category = "invalid"
	// NotFound means the requested resource does not exist. HTTP 404.
	NotFound Category = "not_found"
	// Conflict means the operation conflicts with the current state, for
	// example a duplicate or a stale version. HTTP 409.
	Conflict Category = "conflict"
)

// Valid reports whether c is one of the declared categories.
func (c Category) Valid() bool {
	switch c {
	case Internal, Retryable, Permanent, Auth, Limit, Policy, Invalid, NotFound, Conflict:
		return true
	}
	return false
}

// HTTPStatus returns the HTTP status code for the category. Unknown
// categories map to 500.
func (c Category) HTTPStatus() int {
	switch c {
	case Retryable:
		return http.StatusServiceUnavailable
	case Auth:
		return http.StatusUnauthorized
	case Limit:
		return http.StatusTooManyRequests
	case Policy:
		return http.StatusForbidden
	case Invalid:
		return http.StatusBadRequest
	case NotFound:
		return http.StatusNotFound
	case Conflict:
		return http.StatusConflict
	default:
		return http.StatusInternalServerError
	}
}

// DefaultMessage returns a generic, client-safe message for the category. It
// is used by [PublicMessage] when an error has no public message of its own.
func (c Category) DefaultMessage() string {
	switch c {
	case Retryable:
		return "The service is temporarily unavailable. Try again later."
	case Permanent:
		return "The operation failed."
	case Auth:
		return "Authentication is required or has failed."
	case Limit:
		return "A limit was reached. Try again later."
	case Policy:
		return "The operation is not allowed."
	case Invalid:
		return "The request is invalid."
	case NotFound:
		return "The requested resource was not found."
	case Conflict:
		return "The request conflicts with the current state."
	default:
		return "An internal error occurred."
	}
}
