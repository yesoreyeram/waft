# Changelog

All notable changes to this module are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the module uses
[semantic versioning](https://semver.org/).

## [Unreleased]

### Added

- `Redactor` built with `New` from explicit `Rules`: key rules, pattern rules
  with optional `Check` and `Prefilter`, and classification tags. A pattern
  rule gives its regular expression as text, `Pattern`, with the options to
  compile it with, `Syntax` (`SyntaxPerl`, the default, or `SyntaxPOSIX`) and
  `Longest`, and `New` compiles it (see below).
- `DefaultRules` for common secrets (bearer tokens, JWTs, API keys, PEM private
  keys, URL passwords, assignments) and personal data (email addresses, card
  numbers with a Luhn check).
- `String`, `Error`, `SensitiveKey`, `Attr`, `Header` and `URL`.
- `NewHandler`, a `slog.Handler` wrapper that redacts messages, attributes,
  nested groups and `slog.LogValuer` values. Errors and other `slog.KindAny`
  values reach the next handler only as their checked text, never as the
  original value. The zero `slog.Attr` and empty groups, which handlers omit,
  are passed through unchanged, even under a sensitive key.
- `WithHashKey` for keyed HMAC-SHA256 masks and `WithClasses` to keep only
  some classes of rules.
- Every pattern rule finds its matches in the original text, not in text that
  an earlier rule has rewritten, so rule order does not matter: a card number
  behind `password=` or `Bearer ` is masked whole. Overlapping and adjacent
  matches are merged into one mask, hashed over the merged original text.
  A rule with a capturing group is searched again from the start of each
  value it replaces, so `password= token='a b'` masks both values. The rules
  run again on the result until it is stable, so redaction is idempotent for
  any rules, custom ones included. Text wholly inside an existing mask, or a
  run of adjacent masks, is not redacted again, and a match that overlaps
  part of a mask is widened to the whole mask, never cutting it in two.
  Pathological input that would need too many passes, or a search costing
  more than a fixed multiple of its length, is masked as a whole.
- An unquoted `assignment` value ends only at whitespace or the end of the
  text: punctuation such as `,` `;` `&` `}` `)` `]` is part of the value, even
  at its start. A quoted value runs to its closing quote, honouring backslash
  escapes.
- `Attr` and `Handler` bound their traversal: one budget per top-level call
  (`Attr`, `Handle`, `WithAttrs`) caps nested groups and `LogValue` calls at
  100 levels and 10,000 visits in all, and values past it are masked. A
  `LogValuer` that returns a group holding itself no longer recurses without
  end.
- Values of kind `slog.KindAny`, and hashed values of sensitive keys, are
  written as text by the package's own formatter, never by `fmt` or
  `slog.Value.String`, so a map, slice or pointer that holds itself, or one
  nested 100,000 deep, no longer overflows the stack. The formatter walks
  structs, maps (sorted keys), slices, arrays, pointers and interfaces under
  the same budget (each element, field, map entry and `Error`/`String` call
  is a visit; 1 MiB of text per value), calls `Error` or `String` but never
  `Format`, and writes the mask for a cycle, a channel, function or unsafe
  pointer, and any part past the budget. Its text is close to `%+v`; nested
  pointers are written as `&` and their target rather than an address.
  All of the formatter's work is charged to the budget: a `slog.Value` or
  `slog.Attr` (or a pointer to one) inside a value, and an `errors.Join`
  error, are written by the formatter itself rather than by their `String`
  or `Error` methods, which recurse without a bound (a group that holds
  itself no longer overflows the stack); any string, map key, number or
  `Error`/`String` result that would take the text past 1 MiB is masked
  before it is copied, as is the rest of the value; a `*big.Int`,
  `*big.Rat` or `net.IP` too long to fit is masked without calling
  `String`; a method call on a large value costs one visit per KiB it
  copies; and copying, sorting and checking a map's entries is charged
  before it is done (see below), so a map whose keys cost more than the
  budget left (`map[[1000000]byte]T`) is masked whole. A user `String` or
  `Error` method that builds a huge string is only bounded after it
  returns. Errors logged through `Attr` and `Handler` are written by the
  same formatter, with the same text as `Error()`.
- A sensitive key, or a sensitive `WithGroup`, masks its value without
  looking into it. With `WithHashKey` the value is hashed over the bounded
  formatter's text, or given the plain mask if a part of it was cut.
- `URL` fails closed: a query or fragment parameter whose key or value is not
  validly percent-encoded is masked (the whole parameter if the key is
  malformed). Fragment parameters are decoded as paths, keeping `+`. Userinfo
  passwords are masked whenever `ClassSecret` rules are enabled, otherwise
  only if they contain a pattern match.
  A query or fragment parameter whose decoded key, or whose decoded
  `key=value` text as a whole, holds a pattern match is masked entirely, so a
  token split at a padding `=` (`#Bearer%20abcdefgh==`) is caught.
- The `url-credentials` pattern accepts complete masks in the user name, so
  `postgres://[redacted]:hunter2@db/x` (also with a hashed mask) still has its
  password masked.
- Calls into code outside the package (`Error`, `String` and `LogValue`
  methods) are guarded in `Error`, `Attr` and `Handler`: a method
  that panics, as one may for a typed nil pointer, yields the mask, with no
  panic message or stack trace.
- `Redactor.Error` writes the error with the bounded formatter, like logged errors, so an `errors.Join` tree with shared branches costs one visit per error instead of expanding every branch. A map whose distinct keys compare equal (NaN keys) is masked instead of being written in random iteration order, so hashes of sensitive values are deterministic.
- Every place where work or memory grows with the input is charged to the
  shared budget before it is done, and fails closed:
  - Copying a group no longer allocates the whole group up front: the
    redacted copy grows one visited attribute at a time (the zero `Attr`
    costs a visit too), and once the budget is spent the rest of a group,
    record or `WithAttrs` call is replaced with one `[redacted]=[redacted]`
    attribute instead of a masked copy of every attribute left. A
    10,000-attribute group that holds itself made 1,010,000 attributes;
    it now makes about 10,000. An attribute or formatted value too deep
    to look into costs a visit too.
  - A `LogValue` call costs one more visit per KiB its value receiver
    copies, as `Error` and `String` calls did, also through a pointer.
  - Each KiB of an attribute key, of a string value redacted, and of
    formatted text costs one more visit, so one long string shared by many
    attributes is not scanned again for each of them. A string value that
    costs more than the visits left is masked. An attribute whose key does
    is replaced with one `[redacted]=[redacted]` attribute, in `Attr`,
    `Handle` and `WithAttrs` alike: the key is not passed on, since the
    next handler would write it (eight attributes sharing a 16 MiB key
    wrote 128 MiB).
  - Reading a map entry, which copies its key and value, costs one more
    visit per KiB of the entry, charged for the whole map before any entry
    is read.
  - The cost of sorting map keys is found once per key type, in time
    linear in the types it is made of; a key type of many levels of
    two-field structs, with 2^n leaves but no bytes, used to be walked
    leaf by leaf. Counting the values held by interface keys stops at the
    100 levels that comparing keys looks at. Strings in keys, also inside
    struct, array and interface keys, cost one more visit per KiB, since
    sorting and the equal-key check compare their bytes: keys that share
    a multi-MiB prefix mask the map instead of being compared in full.
  - Errors that wrap others no longer have their `Error` method called
    when its message could hold an unbounded number of wrapped messages.
    `*fs.PathError`, `*os.LinkError`, `*os.SyscallError`, `*url.Error`
    and `*net.OpError` are written by the formatter itself, with the same
    text as `Error()`: their own fields, then the wrapped error under the
    budget and the cycle check (an `errors.Join` tree with shared branches
    wrapped in a `*fs.PathError` used to be expanded in full). The
    `Error` method of any other error with an `Unwrap` method is called
    only after the errors it wraps, counted once per path, are charged
    and fit in the budget (and their known text in 1 MiB); otherwise the
    error is masked. An error that wraps itself is masked rather than
    overflowing the stack. Errors made by `fmt.Errorf` with `%w` are
    called as before: their message is made with them.
  - `Header` shares one budget per call: each value costs a visit, and
    each KiB of a value or a header name one more, charged before it is
    read. Names are taken in sorted order, so the values reached do not
    depend on map order. Values past the budget, and every value of a name
    too long to check, are replaced with the plain mask without being
    scanned or hashed; the result keeps the same names and value counts.
    A 1 MiB value repeated 10,000 times was scanned (or hashed) 10,000
    times. `URL` reads one string, a fixed number of times, and `String`
    already bounds its own work.
- `String` no longer depends on the order of the rules. The limit on
  searching again inside replaced values was one count shared by all rules
  and checked before each search, so one order could reach it (masking the
  whole text) and another not. Each rule's searches are now counted on
  their own against the limit; the work of a call stays bounded by the
  number of rules times the limit. A result that is not a fixed point (pass
  limit or search limit reached) is still the whole mask, so redacting
  twice changes nothing. `FuzzString` checks both: redacting twice, and
  the rules in reverse order.
- Group names get the same protection as keys. A `WithGroup` name is
  charged like a key under a budget of its own (a visit and one per KiB);
  one that costs more is not checked or passed on, since the next handler
  writes it with every record: the group is opened as `[redacted]` and
  every attribute in it is masked. Group attributes in `Attr` and `Handle`,
  and slog attributes inside formatted values, were already charged.
- `Header` charges sorting its names before it sorts, from the names alone:
  n·⌈log2(n+1)⌉ comparisons for n names, each a visit and one more per KiB
  of the longest name. A header whose names cost more than the budget to
  sort (very many names, or long ones) has every value replaced with the
  plain mask, unread, keeping its names and value counts. Because the
  charge does not depend on the order map iteration gives the names (a
  count of the comparisons the sort actually made did), the same header
  gives the same result on every call and in any insertion order, and
  redacting the result again changes nothing.
- A map whose key cost depends on the values of its keys (strings or
  interfaces) is charged as a whole before any key is, rather than key by
  key in map iteration order, so whether it is masked, and the budget left
  for what follows it, no longer change from call to call. A map whose
  keys cost more than the visits left uses them all up and is masked.
- `URL` checks a query or fragment parameter with an empty value as a
  whole, `key=`, as `String` would see it: a rule such as `TKT-(\d+)=` now
  masks `?TKT-123=` and `#TKT-123=`. Empty parameters without a match are
  kept as they are. The user name and password are also checked as a whole,
  `name:password`.
- `URL` checks every candidate when rules overlap and masks the union of
  what they cover: the user name, the password and `name:password`; a
  parameter's key, its value and `key=value`. A match of the pair that
  reaches into a part masks that part, whatever else matched: rules
  `bob:open` and `open` no longer leave `bob` in `bob:open@`, and a rule
  `TKT-(\d+)=` masks `?TKT-123=alice%40example.com` whole, not only the
  email address in its value. Which part a match covers is found from the
  byte ranges the rules mask in the original `name:password` or
  `key=value` text (a part is covered if a range reaches into it or the
  separator), never by comparing the rendered result with the input,
  which can look alike when a part holds mask text: a user name
  `[redacted]hunter2` whose pair is masked from its start renders as
  `[redacted]hunter2:` and used to be kept.
- An error or other `slog.KindAny` value of which the formatter could not
  write some part (a cycle, a channel or function, a part past the budget or
  the text limit, or a method that panicked) is now logged, and returned by
  `Redactor.Error`, as the plain mask as a whole. Passing on the parts that
  were written could expose a secret whose end was cut, such as a PEM
  header and body without the footer the private-key rule needs.
- A typed nil pointer of a standard library error wrapper (`*fs.PathError`,
  `*os.LinkError`, `*os.SyscallError`, `*url.Error`, `*net.OpError`),
  returned by an `Unwrap` method, no longer panics while the wrapped errors
  are counted; it is masked (a nil `*net.OpError` is written `<nil>`, as its
  `Error` method writes it).
- Redacting a result again changes nothing, for every entry point and every
  shape of value: `Attr(Attr(a))` equals `Attr(a)`, a second `Handler` in a
  chain passes on what the first did, `Error(errors.New(Error(err)))` equals
  `Error(err)`, and `Header(Header(h))` equals `Header(h)`. Three gaps let
  a second call mask what the first kept, near the budget:
  - Masks can be longer than what they replace (`x x` becomes
    `[redacted] [redacted]`), so a redacted string cost more to read the
    second time. A string, error message, header value or record message
    whose redacted form is longer now costs one more visit per KiB of the
    difference, and is masked if the budget does not have it.
  - Formatted text was charged per write, a KiB at a time, so a struct of
    fields with long names and values cost a visit per 2 KiB, while the
    same text as a string cost one per KiB. Checking the text against the
    rules, which reads it again, now costs one visit per KiB too.
  - A charge that failed left the budget as it was, so a cheaper part
    after it was still read; a second call, which had more left at that
    point, could then pay for the expensive part and run out before the
    cheaper one. A charge that fails now spends the budget: everything
    after it fails closed, in `Attr`, `Handler`, `Header`, `Error` and the
    formatter alike.
  `Error` also returns the mask for a message that redaction makes longer
  than the formatter's 1 MiB text limit, or that holds `(PANIC=`, the text
  the formatter masks as a recovered panic, since either would be masked
  the second time. `FuzzAttrIdempotent` checks `Attr`, chained handlers and
  `Error` on strings, errors, joined errors, maps, slices, structs,
  pointers, LogValuers, sensitive groups and masks, repeated so that the
  budget runs out at varying points.
- Every copy, comparison and scan is charged before it is done:
  - A map costs one visit per entry copied, on top of a visit per KiB of
    its key and value, and sorting its keys and checking neighbours for
    equal keys costs ⌈log2(n+1)⌉+1 rounds of comparisons for n keys, each
    round the cost of every key. Each key was charged once, although the
    sort compares it about log2(n) times and the equal-key check once
    more, and small entries were copied and sorted without a charge of
    their own. A map of 2,000 `int` keys is now masked whole; one of 700
    fits.
  - Interface keys of different dynamic types are ordered by type name;
    each KiB of that name now costs a visit, so keys whose type names share
    a multi-MiB prefix mask the map instead of being compared in full
    (they were written in a few bytes, and so cost almost nothing).
  - The result of an `Error` or `String` method is checked against the
    text limit and the budget before it is scanned for `(PANIC=`: a method
    that returns the same 8 MiB string each time was scanned in full for
    every attribute that held it.
  - The message of a record is charged to the record's budget, as a string
    attribute is; one that costs more than the budget is masked, and so are
    the attributes after it.
- `URL` is a fixed point on its own result when a mask makes a new match
  with its neighbour. With the rules `open` and `q=\[redacted\]`,
  `?q=x-open-y` became `?q=[redacted]`, then `?[redacted]` on a second
  call (fragments too); with `open` and `bob:\[redacted\]`, PII rules only,
  `https://bob:x-open-y@h/` kept `bob` the first time and masked it the
  second, and a user name masked whole could likewise make a new pair match
  with the password. Each part URL masks is now checked again as it is
  emitted, with the same rules: in the userinfo, a part that the check
  would mask is masked too, until nothing changes (at most two rounds); a
  parameter whose emitted form would change is masked whole. Masks are
  always made from the original text, so hashes still correlate. If even
  that were not a fixed point, which no rule set is known to cause, the
  whole URL would be `[redacted]`. Each part is checked at most three
  times, so the work stays linear in the length of the URL. The path is
  never changed. `TestURLIdempotent` covers both cases, fragments, a user
  name that makes a pair match, the path and hashed masks;
  `FuzzURLIdempotent` checks rule sets that match mask text next to user
  names, passwords, keys and values, and that the whole-URL fallback is
  never reached.
- `String` (and so every entry point) bounds the matches it finds in turn,
  not only the searches again inside replaced values. It used
  `FindAllStringSubmatchIndex`, which finds every match before it returns:
  each search may read on to the end of the text before it settles on a
  match, so a pattern such as `a.*z|(b)` on 64 KiB of `abab...` read the
  text once per match, in time quadratic in its length, past every budget
  (`String` and the slog handler stalled). The matches are now found one
  search at a time, with the same results as `FindAll` (the text before
  each search is context for `^`, `\b` and `\B`, through a second regexp
  per rule, `(?s:.)(pattern)`, run from the rune before it, in the same
  matching mode). Each search reads the text through a reader that counts
  the bytes it reads against the rule's allowance (8 times the length of
  the text, and 4 KiB more), shared with the searches inside replaced
  values, and stops it once the allowance is spent: the whole text is then
  masked. A search of no more than 256 bytes is charged them whole before
  it runs, and runs on the string directly. Text with many matches, each
  found without reading far past it, is still redacted in full. No other
  call in the package runs a regexp over untrusted text (`Prefilter` and
  `Check` are the caller's own functions). `TestSearchReadsBounded` times
  out on the old code; `TestSearchInTurnAsFindAll` checks the matches
  against `FindAll` for patterns with `^`, `\b`, `\B`, empty matches, both
  matching modes and invalid UTF-8.
- **API change:** `PatternRule.Regexp *regexp.Regexp` is replaced by
  `Pattern string`, `Syntax` (`SyntaxPerl` or `SyntaxPOSIX`) and
  `Longest bool`, and `New` compiles the rule itself. To search on after a
  match with the text before it as context, the redactor compiles a second
  regexp from the same expression, and a compiled `*regexp.Regexp` does not
  record the syntax it was compiled with. The second regexp was made by
  reading the first one's text again as Perl syntax, so a rule compiled with
  `regexp.MustCompilePOSIX`, in which `^` and `$` match at every line break,
  lost that after its first match: `^token=(.*)` on twelve lines of
  `token=abc` left the tokens from the third line on visible. Its
  leftmost-longest mode was likewise read from an unexported field by
  reflection, which is gone. Now both regexps come from one source: the
  pattern, parsed with the flags `regexp.Compile` or `regexp.CompilePOSIX`
  uses, and the rule's matching mode. An empty or invalid pattern, or an
  unknown `Syntax`, is an error from `New`, whatever the classes kept.
  `TestPOSIXRuleEveryLine` covers the POSIX case.
  `TestSearchInTurnAsFindAll` compares the matches found in turn with
  `FindAll` in both syntaxes and both matching modes, with `^`, `$`, `(?m)`,
  `(?s)`, `\A`, `\z`, `\b`, `\B`, multi-line text, empty matches and invalid
  UTF-8, and `FuzzSearchInTurn` does on patterns from a small grammar.
- Every copy of an error or `Stringer` receiver is charged before it is
  made, one visit per KiB. The check that counts the errors a wrapper wraps
  called `Unwrap` without charging it, and an `Unwrap` method with a value
  receiver copies the whole value. A 1 MiB value-receiver wrapper shared on
  8,192 paths of an `errors.Join` tree was copied about 3,000 times
  (3 GB) in one `Error`, `Attr` or `Handle` call while each path cost one
  visit; it is now copied at most about ten times, the visits a budget of
  10,000 has for 1 MiB copies. The formatter also takes a value out of
  `reflect` once, not up to three times, and charges that copy too when
  the value was reached through a pointer, field or element (`Interface`
  copies an addressable value). `TestLargeErrorReceiversCharged` counts
  the calls through `Error`, `Attr` and the handler.
- A URL is redacted as its text reads, not as its fields are set, and no
  URL or userinfo the package writes holds a password. `URL.String` writes
  `Opaque` as it is, so `&url.URL{Scheme: "https", Opaque:
  "//u:hunter2@example.com/path"}`, whose `User` is nil, came out of
  `URL` with the password; so did a `Path` or `Host` that String writes
  as a userinfo, and a query in `Opaque`. `URL` now parses the URL's own
  text again before redacting it: that userinfo and query are redacted as
  any other, text that does not parse is the mask, and an opaque part
  that holds an `@` (`https:u:pw@host`, `mailto:a@b`) is written as the
  scheme and the mask. The formatter, which called the `String` method
  of a `*url.URL` or `*url.Userinfo` in an attribute and wrote a
  `url.URL` value's fields, the `Userinfo` password among them, now
  writes every `url.URL` and `url.Userinfo`, as a value or a pointer,
  exported or not, parsed again in the same way, with the password
  replaced by the mask whatever the rules; the URL of a `*url.Error` too.
  `TestURLHandBuilt`, `TestFormattedURLPasswordMasked` and `FuzzURLFields`
  cover these paths.
- The value of a sensitive key that is a mask already is kept, with or
  without a hash key. Without one, a sensitive attribute was the plain
  mask whatever it held, so a hashed mask, the correlation token of an
  earlier redaction with a key, was lost when the record was redacted
  again, while `String`, `Header` and `URL` kept it (and so did `Attr`
  with a key). `TestSensitiveMaskKept` covers `Attr`, one and two
  handlers and a sensitive `WithGroup`.
- Method text is masked for userinfo in every form a URL takes, not only
  after `://`. A `*url.Error` wrapped by `fmt.Errorf` is written by its
  wrapper's `Error`, not by the formatter, and a URL with no scheme
  (`//user:hunter2@db/p`) or an opaque one (`https:user:hunter2@db`) was
  not found; nor was a password holding an apostrophe, which ended the
  authority before its last `@`. The text is now cut only at `/`, `?`,
  `#` and white space, and in each piece that holds an `@`, the text from
  the first `:` to the last `@` is the mask. `TestMethodURLPasswordForms`
  checks each form through `Error`, `Attr` and the handler;
  `FuzzMaskURLPasswords` checks the fixed point and that no password the
  url package parses is left.
- The password of every URL in the text of an `Error` or `String` method
  is masked by the formatter, whatever the rules. An error from outside
  the standard library that wraps a `*url.Error` writes its message, URL
  and password included, itself, so the formatter cannot mask the
  `url.URL` it came from; with rules that match no URL password (only
  `ClassPII`, say) the password was logged. Each authority after `://`
  that holds an `@` now has the text between its first `:` and its last
  `@` replaced by the plain mask (a mask already there is kept); the rest
  of the message stays, so `dial postgres://app:[redacted]@db/app:
  timeout` reads as before. Masking the whole message instead would have
  changed that documented output. A password in such a message is now the
  plain mask even with `WithHashKey`. `TestMethodURLPasswordMasked` pins
  this: wrapped and doubly wrapped `*url.Error`, a join, plain messages,
  a Stringer, an `@` in a path (kept) and a user with no password (kept).
- A time is bounded by its zone name before its text is made. The zone
  name of `time.FixedZone` is the caller's, of any length, and a time's
  `String` method writes it: a sensitive `slog.Time` hashed with
  `WithHashKey`, and a `time.Time` or `*time.Time` inside a value, were
  formatted in full, then found past the text limit and masked without
  the budget being charged, so 200 attributes with a 2 MiB zone name made
  800 MiB of text. The length is now checked and charged first, from
  `Time.Zone`, which does not copy the name; a `time.Time` field of a
  standard library error is bounded the same way.
  `TestTimeZoneNameBounded` covers each path.
- Errors from `New` hold no text of the rules. A rejected pattern rule was
  reported as `pattern rule 3 ("name"): ` and the error of the regexp
  package, which quotes the pattern: a rule for a literal credential, such
  as `hunter2(`, leaked it into the log that reported the failure, and so
  did its unchecked `Name`. The error now names the rule by its index and
  wraps one of `ErrEmptyPattern`, `ErrInvalidPattern`, `ErrUnknownSyntax`
  and `ErrPatternGroups` (new, for `errors.Is`); the regexp error is not
  wrapped. No other error or panic of the package interpolates caller
  data. `TestNewErrorsHoldNoRuleText` covers every reason, through
  `Error()`, `%+v`, `%#v` and every wrapped error.
- The text of a standard library error that wraps others is counted from
  all of its fields, not from a list kept by hand. Before the `Error`
  method of a wrapper from outside the standard library is called, the
  errors it wraps are counted, and the own text of a `*net.OpError` was
  its `Op` and `Net` only: a `Source` or `Addr` whose `String` method
  returns 2 MiB, on many paths of a shared `errors.Join` tree, was
  written once per path (gigabytes) before the result was masked; the
  fields of a `*net.DNSError`, `*strconv.NumError` or `*exec.Error`,
  among others, were not counted at all. Now every field of such an
  error that is not itself an error is bounded by reflection: strings
  and bytes by their quoted length, numbers by 64 bytes, and any value
  with a `String` or `Error` method (a `net.Addr` is user code) by its
  result, the call guarded and charged under the shared budget like
  every other method call; a panic, or a bound past 1 MiB or past the
  budget, masks the error. `TestWrappedStdErrorFieldsCounted` puts an
  oversized value in each rendered field of `*fs.PathError`,
  `*os.LinkError`, `*os.SyscallError`, `*url.Error`, `*net.OpError`,
  `*net.DNSError`, `*net.AddrError`, `*net.ParseError`,
  `*strconv.NumError` and `*exec.Error`.
- URL passwords in the message of an error and the pattern rules' matches
  are found in the same original text and masked in one rewrite. The
  formatter masked the password of each Error or String result before the
  rules ran, and took the `:` of a JSON key for a userinfo separator: with
  the default rules, `{"password":"alice@example.com hunter2"}` became
  `{"password":[redacted] hunter2"}`, the opening quote masked with
  `alice`, so the rule for a quoted value no longer saw it and stopped at
  the space. Now the formatter writes method results as they are, and
  `Error` and the handler mask the union of the rules' ranges and the
  passwords' ranges, at every pass, over the whole message; a `KindAny`
  value whose `String` text holds a password is masked whole, as one a
  rule matches is (its text is no longer passed on with the password
  masked in place). `TestURLPasswordWithRules` covers JSON with double and
  single quotes, `key:"..."`, `key="..."`, a URL beside the JSON, and a
  wrapped error, through `Error`, `Attr`, a Stringer and the handler;
  `FuzzErrorURLRules` checks the fixed point.
- Attribute keys and group names are redacted by the pattern rules.
  `slog.String("alice@example.com", "ok")` and `WithGroup("alice@...")`
  passed the address on unchanged under the default rules, since only
  values were redacted. Every key the handler or `Attr` passes on is now
  redacted: plain and group attributes, empty groups, values past the
  depth limit, sensitive keys and the attributes of a sensitive group,
  and `WithGroup` names. Sensitivity is still found from the original
  key, and a key that grows when masked is charged for its growth.
  `TestKeysRedacted` covers each branch through `Attr` and a handler;
  `TestKeyGrowthCharged` the budget; `FuzzAttrIdempotent` now uses the
  fuzzed text as keys and group names.
- The message of an error that the formatter writes itself, instead of
  calling its `Error` method (an `errors.Join`, or a `*fs.PathError`,
  `*os.LinkError`, `*os.SyscallError`, `*url.Error` or `*net.OpError`),
  is looked at for URL passwords as a method's text is, wherever the error
  is found. Only the message of an error logged at the top was:
  `[]error{&fs.PathError{Op: "open", Path: "//u:hunter2@db/x", ...}}`
  logged `hunter2` under the default rules, whose URL rule needs a scheme.
  `TestNestedStdErrorURLPassword` covers each such type and a join, in a
  slice, struct, pointer, map and `[]any`, through `Attr` and a handler.
  `FuzzErrorURLRules` no longer plants a password with a line end in a
  quoted JSON value, which the assignment rule ends at by design.
