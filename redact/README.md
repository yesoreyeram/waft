# redact

Removes secrets and personal data from log records, HTTP headers, URLs and
error messages before anything leaves the process. Standard library only.

- **Key rules** mark key names as sensitive (`password`, `token`,
  `authorization`, `api_key`, `cookie`, ...). The whole value under a matching
  key is replaced: slog attributes and groups, HTTP headers, URL query and
  fragment parameters.
- **Pattern rules** find sensitive values in free text: bearer tokens, JWTs,
  well-known API key shapes, PEM private keys, URL passwords,
  `password=...` style assignments, email addresses and card numbers (with a
  Luhn check to avoid false positives).
- Every rule carries a **class** (`secret`, `pii`); `WithClasses` keeps only
  some classes.
- Redacted text becomes `[redacted]`, or with `WithHashKey` a keyed
  HMAC-SHA256 digest such as `[redacted:1a2b3c4d]`, so equal values can be
  correlated without being exposed.
- Every pattern finds its matches in the original text, so one rule's mask
  never hides another rule's match (`password=4111 1111 1111 1111` is masked
  whole). Overlapping and adjacent matches become one mask.
- An unquoted `key=value` value ends only at whitespace: `password=a,b;c`
  masks `a,b;c`. In `{"password":x,"id":1}` the rest of the object is masked
  too; this fails closed. Quoted values run to the closing quote.
- Redaction is idempotent, whatever the rules: text inside an existing mask,
  or inside a run of adjacent masks, is never redacted again, while text glued
  to a mask (`[redacted]hunter2`) still is. A URL whose user name is already a
  mask (`postgres://[redacted]:hunter2@db`) still has its password masked.
  This holds for every entry point, also near the budget: `Attr(Attr(a))`
  equals `Attr(a)`, a second `Handler` in a chain changes nothing,
  `Header(Header(h))` equals `Header(h)`, and `Error` returns a message
  that gives itself again as an error. No part of a result costs more to
  redact again than its source did: a redacted value longer than its source
  (masks can be longer than what they replace) is charged the difference.
- Pattern searches are bounded: each rule's searches may read at most 8
  times the length of the text (and 4 KiB more), counted as they read, so a
  pattern such as `a.*z|(b)`, which reads to the end of the text for every
  match, masks the text instead of taking quadratic time.
- The slog traversal is bounded (100 levels; 10,000 attributes, `LogValue`
  calls and formatted elements, fields and map entries per record or call);
  a self-referential `LogValuer`, or a map, slice or pointer that holds
  itself, is masked rather than recursing forever. Work that grows with the
  size of a value is charged to the same budget before it is done (one more
  visit per KiB of text read or written, and per KiB copied by a value
  receiver's `LogValue`, `Error` or `String` method or by reading a map
  entry, and per map entry copied; sorting a map's keys and checking them
  for equal keys is charged ⌈log2(n+1)⌉+1 times the cost of every key; a
  method's result is checked against the budget before it is read), so a
  value shared by many attributes cannot multiply it. A charge that fails
  spends the budget, so everything after it fails closed. Once
  the budget is spent, the rest of a group, record or `With` call is one
  `[redacted]=[redacted]` attribute, not a copy of every attribute left.
  So is an attribute whose key costs more than the budget left: the key is
  not passed on to the next handler.
- `Header` has the same budget per call: each value is a visit, and each
  KiB of a value or a header name one more. Names are taken in sorted
  order, and sorting is charged before it starts, from the number and
  length of the names alone, so the result does not depend on map order; a
  value past the budget is the plain mask, unread. The result keeps every
  name and the number of values under it.
- A `WithGroup` name is charged like a key; one too long for the budget is
  not passed on: the group is opened as `[redacted]`, its attributes masked.
- Attribute keys and group names (in `Attr`, records, `WithAttrs` and
  `WithGroup`) are redacted by the pattern rules as values are, since the
  next handler writes them: `slog.String("alice@example.com", "ok")` is
  passed on as `[redacted]=ok`. Whether a key is sensitive is found from
  the key as given. A key whose masks make it longer is charged for what it
  grows to, as a string value is.
- Values are never handed to `fmt` or to `slog.Value.String`, whose
  recursion has no bound and no cycle check. Under a sensitive key (or in a
  sensitive `WithGroup`) a value is masked without being looked into; with
  `WithHashKey` it is hashed over the text of the package's own bounded
  formatter, or masked plainly if a part of it was cut.
- `URL` is a fixed point on its own result, even with rules that match mask
  text: each masked part (the userinfo, each query or fragment parameter) is
  checked again as it is emitted, and if a mask next to its neighbour makes a
  new match, the part is masked further from its original text (so hashes
  still correlate). The path is never changed.
- URLs fail closed: a query or fragment parameter that is not validly
  percent-encoded is masked, since it cannot be checked. Fragments are decoded
  as paths, so a `+` stays a `+`. Userinfo passwords are always masked when
  `secret` rules are enabled; with `WithClasses(redact.ClassPII)` alone they
  are masked only if they contain personal data. A parameter whose decoded
  key, or whose decoded `key=value` text as a whole, holds a pattern match is
  masked entirely, since a `=` may belong to a token
  (`#Bearer%20abcdefgh==`); a parameter with an empty value is checked as
  `key=`. The user name and password are also checked as a whole
  (`name:password`). When rules overlap, every candidate (each part and
  the pair or parameter as a whole) is checked and the union of what they
  cover is masked. The path is kept as it is.
- Empty groups, which slog handlers omit, stay omitted, even under a
  sensitive key.
- The slog handler logs errors as their redacted `Error()` text, and other
  values of kind `slog.KindAny` as checked text close to `%+v`, so the next
  handler never sees another form of the value such as its `MarshalText` or
  `MarshalJSON` output. The text is written by the package's own formatter:
  `Error()` or `String()` if the type has one (`Format` is never called).
  The password of every userinfo in the message of an error is masked
  whatever the rules, in any form (`scheme://user:password@host`,
  `//user:password@host`, `scheme:user:password@host`, which loses the
  user name too), since a method may write a URL itself (a custom error
  wrapping a `*url.Error`). The text is cut at `/`, `?`, `#` and white
  space, and in each piece with an `@`, everything from the first `:` to
  the last `@` is masked, quotes and `@` included; the rest of the message
  is kept, and a `user@host` with no `:` is left to the rules. These
  passwords and the rules' matches are found in the same original text and
  masked in one rewrite, so neither hides the other's secret:
  `{"password":"alice@example.com hunter2"}` loses the whole value. Any
  other value whose `String()` text, or the message of an error it holds
  (a `*fs.PathError` in a slice or struct, say), holds such a password is
  masked whole, as one a rule matches is. Values are written with
  structs as `{Name:value}`, slices as `[a b]`, maps as `map[k:v]` with
  sorted keys, pointers as `&` and what they point to. A value with a part
  the formatter could not write (a cycle, a channel or function, a part past
  the traversal budget, or a method that panicked) is logged as the plain
  mask as a whole, since the parts written could hold a secret whose end
  was cut. A
  `LogValue`, `Error` or `String` method that panics, as one may for a typed
  nil pointer, is logged as the mask, without the panic message; it never
  crashes the handler. A method that never returns is user code and is not
  bounded. All of the formatter's own work is charged to the traversal
  budget: `slog.Value`, `slog.Attr` and `errors.Join` errors are written by
  the formatter itself, not their unbounded `String`/`Error` methods, and so
  are `*fs.PathError`, `*os.LinkError`, `*os.SyscallError`, `*url.Error`
  and `*net.OpError`, whose `Error` methods write the error they wrap; the
  `Error` method of any other error that wraps errors is called only once
  the errors it wraps, counted once per path, fit in the budget (with the
  text of every field of a standard library wrapper, such as the
  `net.Addr` of a `*net.OpError`, whose `String` method is charged), and the
  error is masked otherwise (`fmt.Errorf` `%w` errors, whose message is made
  with them, are called as usual); any string, key or method result that
  would pass 1 MiB of text is masked before it is copied; and a map whose
  entries are too costly to copy and sort (such as 2,000 `int` keys,
  `[1000000]byte` keys, or string keys, or interface keys' type names,
  sharing a multi-MiB prefix) is masked whole.
- A `Redactor` is immutable and safe for concurrent use. There is no global
  state.

## Example

```go
r, err := redact.New(redact.DefaultRules())
if err != nil {
	return err
}

// Logs: wrap any slog.Handler.
log := slog.New(redact.NewHandler(slog.NewJSONHandler(os.Stdout, nil), r))
log.Info("calling api", "api_key", key, "user", "alice@example.com")
// {"level":"INFO","msg":"calling api","api_key":"[redacted]","user":"[redacted]"}

// Headers, URLs and errors.
safeHeaders := r.Header(req.Header)             // redacted copy
safeURL := r.URL(req.URL)                       // userinfo password, sensitive and malformed params masked
safeErr := r.Error(err)                         // "dial postgres://app:[redacted]@db/app: timeout"
text := r.String("Authorization: Bearer eyJ...") // "Authorization: Bearer [redacted]"
```

Add your own rules:

```go
rules := redact.DefaultRules()
rules.Keys = append(rules.Keys, redact.KeyRule{Name: "ssn", Class: redact.ClassPII})
rules.Patterns = append(rules.Patterns, redact.PatternRule{
	Name:    "internal-ticket",
	Class:   redact.ClassSecret,
	Pattern: `TKT-(\d+)`, // only the first group is replaced
})
r, err := redact.New(rules)
```

A pattern rule is the text of a regular expression, not a compiled
`*regexp.Regexp`: `New` compiles it itself, from `Pattern` and the options
beside it, `Syntax` (`SyntaxPerl`, as `regexp.Compile`, the default, or
`SyntaxPOSIX`, as `regexp.CompilePOSIX`) and `Longest`. A compiled regexp
does not record whether it was compiled as Perl or POSIX syntax, which differ
in what `^`, `$` and `.` match, and the redactor needs to compile a second
regexp from the same expression to search on after a match.

`URL` redacts what the text of a URL says: a URL built by hand is
parsed again from its own `String` first, so a userinfo or query that
`Opaque`, `Host` or `Path` holds is found. A URL or `url.Userinfo` logged as
a value is written with its password masked, whatever the rules.

An error from `New` names a rule by its index and a reason from a fixed set
(`ErrEmptyPattern`, `ErrInvalidPattern`, `ErrUnknownSyntax`,
`ErrPatternGroups`, for `errors.Is`). It never holds a rule's `Pattern` or
`Name`, or the regexp package's error, which quotes the pattern: a rule that
matches a literal credential can be logged as rejected without leaking it.

## Cost

Text with nothing to redact costs a few hundred nanoseconds per string: each
default pattern has a cheap prefilter that skips its regular expression when a
required literal is missing. Run `go test -bench=. ./...` for numbers on your
machine.

## Non-goals

- **Detecting every secret.** Patterns are a safety net; keep secrets out of
  logs in the first place.
- **Redacting arbitrary structs.** Values of kind `slog.KindAny` are checked
  through their text (close to `%+v`), passed on as that string, and masked
  as a whole if it contains a match.
  Implement `slog.LogValuer` to control what a type logs.
- **URL paths.** Tokens embedded in paths are not removed.
- **Reversible masking or tokenisation.** Hashes are one-way and truncated to
  32 bits; they are for correlation, not lookup.
- **Encrypting or storing secrets.** See the `secrets` module.

## License

Apache-2.0, see [LICENSE](LICENSE).
