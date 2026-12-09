// Package paginate pages through API responses safely.
//
// The package does not send requests. The caller supplies a [Fetch] function
// that fetches one page for a [Request], and a [Strategy] that decides which
// page comes next. [Collect] runs the two together under hard [Limits] on the
// number of pages, items, bytes and total time, and stops on an empty page, a
// missing next link or a repeated request.
//
// # Strategies
//
// A [Strategy] is a small value behind one interface:
//
//   - [Cursor]: the API returns an opaque token with each page;
//   - [Offset]: items are skipped with an offset, which advances by the
//     number of items returned;
//   - [PageNumber]: pages are numbered from 1;
//   - [Link]: the next page is the rel="next" link of the Link header
//     (RFC 8288), and must stay on the origin of the first request.
//
// # Partial results
//
// A run that stops early is not an error unless something failed. [Result]
// keeps the items fetched so far and says why paging stopped in
// [Result.Reason]. [Result.Partial] is true for every reason except a normal
// end. Errors come back as [faults] errors with the codes declared in this
// package. The module's own errors never include a cursor value or a URL.
package paginate
