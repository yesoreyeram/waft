package paginate

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"github.com/yesoreyeram/waft/faults"
)

// Default limits, used for every [Limits] field left at zero.
const (
	defaultMaxPages    = 100
	defaultMaxItems    = 10_000
	defaultMaxBytes    = 64 << 20
	defaultMaxDuration = 5 * time.Minute
)

// Request describes the page to fetch. A [Strategy] sets the field its API
// pages by, and the [Fetch] function turns the request into a query or an
// HTTP request. Requests are compared without Index to detect repeats.
type Request struct {
	// Index is the 0-based number of the request in this run. [Collect] sets
	// it; it does not take part in repeat detection.
	Index int
	// Cursor is the token the previous page returned. Empty for the first
	// page. Never put it in an error or a log.
	Cursor string
	// Offset is the number of items to skip.
	Offset int64
	// Page is the 1-based page number.
	Page int64
	// URL is the absolute URL to fetch, for the [Link] strategy. Never put it
	// in an error or a log: it may carry credentials.
	URL string
}

// key returns r without its Index, the form used to detect repeats.
func (r Request) key() Request {
	r.Index = 0
	// A fragment is never sent, so requests that differ only by it are the same.
	if u, err := url.Parse(r.URL); err == nil && u.Fragment != "" {
		u.Fragment, u.RawFragment = "", ""
		r.URL = u.String()
	}
	return r
}

// Response is what a [Strategy] learns from a fetched page.
type Response struct {
	// Count is the number of items on the page.
	Count int
	// Cursor is the next-page token the API returned; empty when it returned
	// none.
	Cursor string
	// Header holds the response headers. [Link] reads the Link header from it.
	Header http.Header
}

// Page is one fetched page, returned by a [Fetch] function.
type Page[T any] struct {
	// Items are the items on the page.
	Items []T
	// Bytes is the size of the response the page was read from. [Collect]
	// adds it up against [Limits.MaxBytes]. The fetch function must report
	// it, because [Collect] cannot see the wire. It must not be negative.
	Bytes int64
	// Cursor is the next-page token the API returned, if any.
	Cursor string
	// Header holds the response headers, for the [Link] strategy.
	Header http.Header
}

// Fetch fetches the page described by req. It must honour ctx. Its errors
// are classified with [faults]. [Collect] wraps them with [CodeFetchFailed]
// and keeps their category, but the text of the original error stays in
// [faults.Error.Error] (the logs). So the fetch function must keep cursor
// values and credentials out of its errors.
type Fetch[T any] func(ctx context.Context, req Request) (Page[T], error)

// Limits bounds a run. A field left at zero takes its default: 100 page
// requests, 10 000 items, 64 MiB of response bytes and 5 minutes. A negative
// field is an error ([CodeInvalidConfig]).
type Limits struct {
	// MaxPages is the number of page requests a run may send.
	MaxPages int
	// MaxItems is the number of items a run may keep. A page that would
	// exceed it is cut short.
	MaxItems int
	// MaxBytes is the sum of the reported sizes of the pages a run keeps. A
	// page that would exceed it is not kept.
	MaxBytes int64
	// MaxDuration is the total time of the run, from the call to [Collect]
	// until it returns. It is applied as a context deadline.
	MaxDuration time.Duration
}

// resolve checks l and fills in the defaults.
func (l Limits) resolve() (Limits, error) {
	switch {
	case l.MaxPages < 0:
		return l, invalidConfig("MaxPages is negative")
	case l.MaxItems < 0:
		return l, invalidConfig("MaxItems is negative")
	case l.MaxBytes < 0:
		return l, invalidConfig("MaxBytes is negative")
	case l.MaxDuration < 0:
		return l, invalidConfig("MaxDuration is negative")
	}
	if l.MaxPages == 0 {
		l.MaxPages = defaultMaxPages
	}
	if l.MaxItems == 0 {
		l.MaxItems = defaultMaxItems
	}
	if l.MaxBytes == 0 {
		l.MaxBytes = defaultMaxBytes
	}
	if l.MaxDuration == 0 {
		l.MaxDuration = defaultMaxDuration
	}
	return l, nil
}

// Reason says why a run stopped. The values are stable strings.
type Reason string

// The reasons a run stops for. [ReasonNoNext] and [ReasonEmptyPage] are the
// normal ends; every other reason makes the [Result] partial.
const (
	// ReasonNoNext means the strategy found no next page. Complete.
	ReasonNoNext Reason = "no_next"
	// ReasonEmptyPage means a page held no items. Complete.
	ReasonEmptyPage Reason = "empty_page"
	// ReasonRepeatedCursor means the next request was one the run had already
	// sent, so the API is looping. Partial.
	ReasonRepeatedCursor Reason = "repeated_cursor"
	// ReasonMaxPages means [Limits.MaxPages] was reached. Partial.
	ReasonMaxPages Reason = "max_pages"
	// ReasonMaxItems means [Limits.MaxItems] was reached. Partial.
	ReasonMaxItems Reason = "max_items"
	// ReasonMaxBytes means [Limits.MaxBytes] was reached. Partial.
	ReasonMaxBytes Reason = "max_bytes"
	// ReasonMaxDuration means [Limits.MaxDuration] ran out. Partial.
	ReasonMaxDuration Reason = "max_duration"
	// ReasonCanceled means the caller's context was done. Partial, and
	// [Collect] returns the context's error.
	ReasonCanceled Reason = "canceled"
	// ReasonError means a page or a link failed. Partial, and [Collect]
	// returns the error.
	ReasonError Reason = "error"
)

// Result is what [Collect] returned for a run.
type Result[T any] struct {
	// Items are the items of every page the run kept, in order.
	Items []T
	// Pages is the number of pages whose items are in Items, including an
	// empty last page. A page dropped for [Limits.MaxBytes] is not counted.
	Pages int
	// Bytes is the sum of the sizes of the pages counted in Pages.
	Bytes int64
	// Reason says why the run stopped.
	Reason Reason
	// Partial is true when Items may not hold every item: any reason other
	// than [ReasonNoNext] or [ReasonEmptyPage].
	Partial bool
}

// Option configures [Collect].
type Option func(*options)

type options struct {
	limits Limits
}

// WithLimits sets the bounds of the run. See [Limits].
func WithLimits(l Limits) Option {
	return func(o *options) { o.limits = l }
}

// Collect runs s and fetch until the API has no more pages or a limit stops
// the run, and returns the items kept.
//
// A limit, an empty page, a missing next link or a repeated request ends the
// run without an error; [Result.Reason] and [Result.Partial] say which. An
// error ends the run with the items fetched so far and the error. If the
// caller's context is done, Collect returns its error. If only
// [Limits.MaxDuration] ran out, the run ends with [ReasonMaxDuration] and no
// error. A nil strategy or fetch, or an invalid limit, is a
// [CodeInvalidConfig] error and nothing is fetched.
func Collect[T any](ctx context.Context, s Strategy, fetch Fetch[T], opts ...Option) (Result[T], error) {
	var o options
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	lim, err := o.limits.resolve()
	if err != nil {
		return Result[T]{}, err
	}
	if s == nil || fetch == nil {
		return Result[T]{}, invalidConfig("a strategy and a fetch function are required")
	}
	if l, ok := s.(*Link); ok && (l == nil || l.start == nil) {
		return Result[T]{}, invalidConfig("use NewLink to create a Link strategy")
	}

	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, lim.MaxDuration)
	defer cancel()

	var res Result[T]
	stop := func(reason Reason) (Result[T], error) {
		res.Reason = reason
		res.Partial = reason != ReasonNoNext && reason != ReasonEmptyPage
		return res, nil
	}
	fail := func(reason Reason, err error) (Result[T], error) {
		res.Reason = reason
		res.Partial = true
		return res, err
	}
	// expired ends the run once ctx is done. The caller's own cancellation is
	// an error; the run's deadline is a limit.
	expired := func() (Result[T], error) {
		if err := parent.Err(); err != nil {
			return fail(ReasonCanceled, err)
		}
		return stop(ReasonMaxDuration)
	}

	req := s.First()
	seen := map[Request]struct{}{req.key(): {}}
	for fetches := 0; ; fetches++ {
		if ctx.Err() != nil {
			return expired()
		}
		req.Index = fetches
		page, err := fetch(ctx, req)
		if err != nil {
			if ctx.Err() != nil {
				return expired()
			}
			return fail(ReasonError, faults.Wrap(err, faults.CategoryOf(err), CodeFetchFailed,
				"The page could not be fetched."))
		}
		if page.Bytes < 0 {
			return fail(ReasonError, invalidPage())
		}
		if page.Bytes > lim.MaxBytes-res.Bytes {
			// A fetch that cancelled the run or ran past the deadline ends it
			// as such, not as a byte limit.
			if ctx.Err() != nil {
				return expired()
			}
			return stop(ReasonMaxBytes)
		}

		room := lim.MaxItems - len(res.Items)
		kept := page.Items
		cut := len(kept) > room
		if cut {
			kept = kept[:room]
		}
		res.Items = append(res.Items, kept...)
		res.Pages++
		res.Bytes += page.Bytes
		// A successful fetch can still race with cancellation or the deadline.
		// Recheck after the page is kept, so completion is never reported late.
		if ctx.Err() != nil {
			return expired()
		}
		if len(page.Items) == 0 {
			return stop(ReasonEmptyPage)
		}
		if cut {
			return stop(ReasonMaxItems)
		}

		next, ok, err := s.Next(req, Response{Count: len(page.Items), Cursor: page.Cursor, Header: page.Header})
		if ctx.Err() != nil {
			return expired()
		}
		if err != nil {
			return fail(ReasonError, err)
		}
		if !ok {
			return stop(ReasonNoNext)
		}
		if _, dup := seen[next.key()]; dup {
			return stop(ReasonRepeatedCursor)
		}
		seen[next.key()] = struct{}{}
		switch {
		case fetches+1 >= lim.MaxPages:
			return stop(ReasonMaxPages)
		case len(res.Items) >= lim.MaxItems:
			return stop(ReasonMaxItems)
		case res.Bytes >= lim.MaxBytes:
			return stop(ReasonMaxBytes)
		}
		req = next
	}
}
