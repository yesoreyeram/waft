// Package faults is the shared error model of Waft.
//
// Every Waft module reports failures as [*Error] values so that retries,
// the API, alerts and audit all read errors the same way. An [Error] has:
//
//   - a stable Code such as "connector.rate_limited" (see [ValidateCode]);
//   - a [Category] that says how callers should react (retry, fix the
//     request, authenticate, ...);
//   - a public Message that is safe to show to clients;
//   - an internal Detail for logs only;
//   - an optional Cause, reachable with [errors.Is], [errors.As] and
//     [errors.Unwrap];
//   - a few [log/slog] attributes for logs.
//
// # Reading errors
//
// [CategoryOf], [CodeOf], [IsRetryable] and [PublicMessage] walk the wrapped
// error chain and use the outermost [*Error] they find, so an outer layer can
// reclassify an inner failure by wrapping it. Errors that carry no [*Error]
// are classified as follows:
//
//   - [context.DeadlineExceeded]: category [Retryable], code
//     [CodeDeadlineExceeded]. A timeout is usually transient, but a retry loop
//     must still stop once its own context is done.
//   - [context.Canceled]: category [Permanent], code [CodeCanceled]. The
//     caller gave up; retrying the same operation is pointless.
//   - anything else: category [Internal], code [CodeUnknown].
//
// # Public and internal text
//
// Only Message is meant for clients. [PublicMessage] returns it, or a generic
// message for the category, and never returns Detail, the cause's text or
// [Error.Error]. Error() and [Error.LogValue] include the internal detail and
// the cause and are meant for logs. Never put secrets in any of these fields.
//
// # Codes
//
// Codes are part of the public contract: clients, alerts and dashboards match
// on them, so a code never changes meaning once released. A code is a
// lowercase, dot-separated name of the form "<namespace>.<reason>", for
// example "connector.rate_limited" or "auth.token_expired". The namespace is
// usually the module name. [ValidateCode] checks the format. There is no
// global registry: each module declares its codes as exported constants and
// lists them in its documentation.
//
// # HTTP
//
// [HTTPStatus] maps an error to an HTTP status code and [NewProblem] builds an
// RFC 9457 problem details body from it.
package faults
