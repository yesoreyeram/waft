// Package redact removes secrets and personal data from text, log
// attributes, HTTP headers, URLs and error messages before they leave the
// process.
//
// A [Redactor] is built once from explicit [Rules] and is then immutable and
// safe for concurrent use. Rules come in two forms:
//
//   - [KeyRule] marks a key name as sensitive (password, token,
//     authorization, ...). Any value stored under a matching key is replaced
//     as a whole: a slog attribute, an HTTP header or a URL query parameter.
//   - [PatternRule] finds sensitive values inside free text with a regular
//     expression (bearer tokens, API keys, JWTs, email addresses, card
//     numbers, ...). Only the matching text is replaced.
//
// Every rule carries a [Class] such as [ClassSecret] or [ClassPII];
// [WithClasses] keeps only the rules of the given classes.
//
// Redacted text is replaced with [Mask]. With [WithHashKey] it is replaced
// with a keyed HMAC-SHA256 digest instead, "[redacted:1a2b3c4d]", so equal
// values can be correlated across log lines without being exposed.
//
// [NewHandler] wraps any [log/slog.Handler] so that every record is redacted
// before it is written.
//
// Redaction is a safety net, not a guarantee: patterns cannot recognise every
// secret. Keep secrets out of logs in the first place, and use this package
// to catch what slips through.
package redact
