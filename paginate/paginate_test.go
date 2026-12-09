package paginate_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/yesoreyeram/waft/faults"
	"github.com/yesoreyeram/waft/paginate"
)

// secret stands in for a cursor value or credential. No error may contain it.
const secret = "secret-cursor-value"

type page = paginate.Page[string]

// seq serves pages[i] for the i-th request. Requests past the end fail.
func seq(pages ...page) paginate.Fetch[string] {
	return func(_ context.Context, req paginate.Request) (page, error) {
		if req.Index >= len(pages) {
			return page{}, errors.New("unexpected request")
		}
		return pages[req.Index], nil
	}
}

// endless serves an unbounded stream: page i has one item, named after i,
// and cursor "c<i+1>".
func endless(_ context.Context, req paginate.Request) (page, error) {
	return page{
		Items:  []string{fmt.Sprint(req.Index)},
		Bytes:  1,
		Cursor: fmt.Sprintf("c%d", req.Index+1),
	}, nil
}

func mustLink(t *testing.T, start string) *paginate.Link {
	t.Helper()
	l, err := paginate.NewLink(start)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func linkHeader(v string) http.Header {
	return http.Header{"Link": {v}}
}

func TestCollect(t *testing.T) {
	const start = "https://api.example.com/items"
	tests := []struct {
		name        string
		strategy    paginate.Strategy
		fetch       paginate.Fetch[string]
		opts        []paginate.Option
		wantItems   []string
		wantPages   int
		wantBytes   int64
		wantReason  paginate.Reason
		wantPartial bool
		wantCode    string
		wantCat     faults.Category
	}{
		{
			name:     "cursor until no cursor",
			strategy: paginate.Cursor{},
			fetch: seq(
				page{Items: []string{"a", "b"}, Bytes: 10, Cursor: "c1"},
				page{Items: []string{"c"}, Bytes: 5, Cursor: "c2"},
				page{Items: []string{"d"}, Bytes: 5},
			),
			wantItems: []string{"a", "b", "c", "d"}, wantPages: 3, wantBytes: 20,
			wantReason: paginate.ReasonNoNext,
		},
		{
			name:     "offset stops at an empty page",
			strategy: paginate.Offset{},
			fetch: seq(
				page{Items: []string{"a", "b"}},
				page{Items: []string{"c"}},
				page{},
			),
			wantItems: []string{"a", "b", "c"}, wantPages: 3,
			wantReason: paginate.ReasonEmptyPage,
		},
		{
			name:     "page number stops at an empty page",
			strategy: paginate.PageNumber{},
			fetch: seq(
				page{Items: []string{"a"}},
				page{Items: []string{"b"}},
				page{},
			),
			wantItems: []string{"a", "b"}, wantPages: 3,
			wantReason: paginate.ReasonEmptyPage,
		},
		{
			name:      "empty first page",
			strategy:  paginate.Cursor{},
			fetch:     seq(page{}),
			wantPages: 1, wantReason: paginate.ReasonEmptyPage,
		},
		{
			name:     "link header until no next link",
			strategy: mustLink(t, start),
			fetch: func(_ context.Context, req paginate.Request) (page, error) {
				switch req.URL {
				case start:
					return page{Items: []string{"a"}, Header: linkHeader(`</items?page=2>; rel="next"`)}, nil
				case "https://api.example.com/items?page=2":
					return page{Items: []string{"b"}}, nil
				}
				return page{}, errors.New("unexpected URL " + req.URL)
			},
			wantItems: []string{"a", "b"}, wantPages: 2,
			wantReason: paginate.ReasonNoNext,
		},
		{
			name:     "repeated cursor stops the run",
			strategy: paginate.Cursor{},
			fetch: seq(
				page{Items: []string{"a"}, Cursor: "x"},
				page{Items: []string{"b"}, Cursor: "y"},
				page{Items: []string{"c"}, Cursor: "x"},
			),
			wantItems: []string{"a", "b", "c"}, wantPages: 3,
			wantReason: paginate.ReasonRepeatedCursor, wantPartial: true,
		},
		{
			name:      "max pages",
			strategy:  paginate.Cursor{},
			fetch:     endless,
			opts:      []paginate.Option{paginate.WithLimits(paginate.Limits{MaxPages: 2})},
			wantItems: []string{"0", "1"}, wantPages: 2, wantBytes: 2,
			wantReason: paginate.ReasonMaxPages, wantPartial: true,
		},
		{
			name:     "max items cuts the page short",
			strategy: paginate.Cursor{},
			fetch: seq(
				page{Items: []string{"a", "b"}, Cursor: "c1"},
				page{Items: []string{"c", "d"}, Cursor: "c2"},
			),
			opts:      []paginate.Option{paginate.WithLimits(paginate.Limits{MaxItems: 3})},
			wantItems: []string{"a", "b", "c"}, wantPages: 2,
			wantReason: paginate.ReasonMaxItems, wantPartial: true,
		},
		{
			name:     "max items reached exactly stops before the next page",
			strategy: paginate.Cursor{},
			fetch: seq(
				page{Items: []string{"a", "b"}, Cursor: "c1"},
				page{Items: []string{"c"}},
			),
			opts:      []paginate.Option{paginate.WithLimits(paginate.Limits{MaxItems: 2})},
			wantItems: []string{"a", "b"}, wantPages: 1,
			wantReason: paginate.ReasonMaxItems, wantPartial: true,
		},
		{
			name:     "max bytes drops the page that would exceed it",
			strategy: paginate.Cursor{},
			fetch: seq(
				page{Items: []string{"a"}, Bytes: 4, Cursor: "c1"},
				page{Items: []string{"b"}, Bytes: 4, Cursor: "c2"},
				page{Items: []string{"c"}, Bytes: 4, Cursor: "c3"},
			),
			opts:      []paginate.Option{paginate.WithLimits(paginate.Limits{MaxBytes: 10})},
			wantItems: []string{"a", "b"}, wantPages: 2, wantBytes: 8,
			wantReason: paginate.ReasonMaxBytes, wantPartial: true,
		},
		{
			name:     "max bytes reached exactly stops before fetching",
			strategy: paginate.Cursor{},
			fetch: seq(
				page{Items: []string{"a"}, Bytes: 4, Cursor: "c1"},
				page{Items: []string{"b"}, Bytes: 4, Cursor: "c2"},
			),
			opts:      []paginate.Option{paginate.WithLimits(paginate.Limits{MaxBytes: 8})},
			wantItems: []string{"a", "b"}, wantPages: 2, wantBytes: 8,
			wantReason: paginate.ReasonMaxBytes, wantPartial: true,
		},
		{
			name:     "max duration while a fetch is blocked",
			strategy: paginate.Cursor{},
			fetch: func(ctx context.Context, _ paginate.Request) (page, error) {
				<-ctx.Done()
				return page{}, ctx.Err()
			},
			opts:       []paginate.Option{paginate.WithLimits(paginate.Limits{MaxDuration: 20 * time.Millisecond})},
			wantReason: paginate.ReasonMaxDuration, wantPartial: true,
		},
		{
			name:     "max duration when a fetch ignores the deadline",
			strategy: paginate.Cursor{},
			fetch: func(ctx context.Context, req paginate.Request) (page, error) {
				if req.Index == 0 {
					<-ctx.Done()
					return page{Items: []string{"a"}, Cursor: "c1"}, nil
				}
				return page{}, errors.New("must not be called")
			},
			opts:       []paginate.Option{paginate.WithLimits(paginate.Limits{MaxDuration: 20 * time.Millisecond})},
			wantItems:  []string{"a"},
			wantPages:  1,
			wantReason: paginate.ReasonMaxDuration, wantPartial: true,
		},
		{
			name:     "fetch error keeps the items so far",
			strategy: paginate.Cursor{},
			fetch: func(_ context.Context, req paginate.Request) (page, error) {
				if req.Index == 0 {
					return page{Items: []string{"a"}, Cursor: secret}, nil
				}
				return page{}, faults.New(faults.Retryable, "upstream.down", "Down.").WithDetail("503")
			},
			wantItems: []string{"a"}, wantPages: 1,
			wantReason: paginate.ReasonError, wantPartial: true,
			wantCode: paginate.CodeFetchFailed, wantCat: faults.Retryable,
		},
		{
			name:     "fetch error keeps the category of the cause",
			strategy: paginate.Cursor{},
			fetch: func(context.Context, paginate.Request) (page, error) {
				return page{}, faults.New(faults.Auth, "auth.token_expired", "Expired.")
			},
			wantReason: paginate.ReasonError, wantPartial: true,
			wantCode: paginate.CodeFetchFailed, wantCat: faults.Auth,
		},
		{
			name:     "malformed link header",
			strategy: mustLink(t, start),
			fetch: func(context.Context, paginate.Request) (page, error) {
				return page{Items: []string{"a"}, Header: linkHeader(`<https://x.example.com/`)}, nil
			},
			wantItems: []string{"a"}, wantPages: 1,
			wantReason: paginate.ReasonError, wantPartial: true,
			wantCode: paginate.CodeBadLink, wantCat: faults.Permanent,
		},
		{
			name:     "next link on another origin is not followed",
			strategy: mustLink(t, start),
			fetch: func(context.Context, paginate.Request) (page, error) {
				return page{Items: []string{"a"}, Header: linkHeader(`<https://evil.example.net/?token=` + secret + `>; rel="next"`)}, nil
			},
			wantItems: []string{"a"}, wantPages: 1,
			wantReason: paginate.ReasonError, wantPartial: true,
			wantCode: paginate.CodeCrossOriginLink, wantCat: faults.Policy,
		},
		{
			name:     "negative page size is a bug in the fetch function",
			strategy: paginate.Cursor{},
			fetch: func(context.Context, paginate.Request) (page, error) {
				return page{Items: []string{"a"}, Bytes: -1}, nil
			},
			wantReason: paginate.ReasonError, wantPartial: true,
			wantCode: paginate.CodeInvalidPage, wantCat: faults.Internal,
		},
		{
			name:     "negative limit",
			strategy: paginate.Cursor{},
			fetch:    seq(page{}),
			opts:     []paginate.Option{paginate.WithLimits(paginate.Limits{MaxItems: -1})},
			wantCode: paginate.CodeInvalidConfig, wantCat: faults.Invalid,
		},
		{
			name:     "nil strategy",
			strategy: nil,
			fetch:    seq(page{}),
			wantCode: paginate.CodeInvalidConfig, wantCat: faults.Invalid,
		},
		{
			name:     "nil fetch",
			strategy: paginate.Cursor{},
			fetch:    nil,
			wantCode: paginate.CodeInvalidConfig, wantCat: faults.Invalid,
		},
		{
			name:      "zero limits take the defaults",
			strategy:  paginate.Cursor{},
			fetch:     seq(page{Items: []string{"a"}, Cursor: "c1"}, page{Items: []string{"b"}}),
			opts:      []paginate.Option{nil, paginate.WithLimits(paginate.Limits{})},
			wantItems: []string{"a", "b"}, wantPages: 2,
			wantReason: paginate.ReasonNoNext,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := paginate.Collect(context.Background(), tt.strategy, tt.fetch, tt.opts...)
			if tt.wantCode != "" {
				if err == nil {
					t.Fatalf("want error %s, got nil", tt.wantCode)
				}
				if got := faults.CodeOf(err); got != tt.wantCode {
					t.Errorf("code = %s, want %s (%v)", got, tt.wantCode, err)
				}
				if got := faults.CategoryOf(err); got != tt.wantCat {
					t.Errorf("category = %s, want %s", got, tt.wantCat)
				}
			} else if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if err != nil && strings.Contains(err.Error(), secret) {
				t.Errorf("error leaks the cursor: %v", err)
			}
			if !slices.Equal(res.Items, tt.wantItems) {
				t.Errorf("items = %v, want %v", res.Items, tt.wantItems)
			}
			if res.Pages != tt.wantPages {
				t.Errorf("pages = %d, want %d", res.Pages, tt.wantPages)
			}
			if res.Bytes != tt.wantBytes {
				t.Errorf("bytes = %d, want %d", res.Bytes, tt.wantBytes)
			}
			if res.Reason != tt.wantReason {
				t.Errorf("reason = %q, want %q", res.Reason, tt.wantReason)
			}
			if res.Partial != tt.wantPartial {
				t.Errorf("partial = %v, want %v", res.Partial, tt.wantPartial)
			}
		})
	}
}

func TestCollectCallerCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	called := false
	res, err := paginate.Collect(ctx, paginate.Cursor{}, func(context.Context, paginate.Request) (page, error) {
		called = true
		return page{}, nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if faults.CodeOf(err) != faults.CodeCanceled {
		t.Errorf("code = %s", faults.CodeOf(err))
	}
	if called {
		t.Error("fetch called after cancellation")
	}
	if res.Reason != paginate.ReasonCanceled || !res.Partial {
		t.Errorf("reason = %q partial = %v", res.Reason, res.Partial)
	}
}

func TestCollectCallerCanceledDuringFetch(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	res, err := paginate.Collect(ctx, paginate.Cursor{}, func(ctx context.Context, _ paginate.Request) (page, error) {
		cancel()
		return page{}, ctx.Err()
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if res.Reason != paginate.ReasonCanceled {
		t.Errorf("reason = %q", res.Reason)
	}
}

func TestRequestsPerStrategy(t *testing.T) {
	const start = "https://api.example.com/items"
	tests := []struct {
		name     string
		strategy paginate.Strategy
		fetch    paginate.Fetch[string]
		want     []paginate.Request
	}{
		{
			name:     "cursor",
			strategy: paginate.Cursor{},
			fetch: seq(
				page{Items: []string{"a"}, Cursor: "c1"},
				page{Items: []string{"b"}, Cursor: "c2"},
				page{Items: []string{"c"}},
			),
			want: []paginate.Request{{}, {Cursor: "c1"}, {Cursor: "c2"}},
		},
		{
			name:     "offset advances by the items returned",
			strategy: paginate.Offset{},
			fetch: seq(
				page{Items: []string{"a", "b"}},
				page{Items: []string{"c"}},
				page{},
			),
			want: []paginate.Request{{}, {Offset: 2}, {Offset: 3}},
		},
		{
			name:     "page number",
			strategy: paginate.PageNumber{},
			fetch: seq(
				page{Items: []string{"a"}},
				page{Items: []string{"b"}},
				page{},
			),
			want: []paginate.Request{{Page: 1}, {Page: 2}, {Page: 3}},
		},
		{
			name:     "link",
			strategy: mustLink(t, start),
			fetch: func(_ context.Context, req paginate.Request) (page, error) {
				if req.URL == start {
					return page{Items: []string{"a"}, Header: linkHeader(`</items?page=2>; rel=next`)}, nil
				}
				return page{Items: []string{"b"}}, nil
			},
			want: []paginate.Request{{URL: start}, {URL: "https://api.example.com/items?page=2"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []paginate.Request
			record := func(ctx context.Context, req paginate.Request) (page, error) {
				seen := req
				seen.Index = 0
				got = append(got, seen)
				return tt.fetch(ctx, req)
			}
			if _, err := paginate.Collect(context.Background(), tt.strategy, record); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("requests = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestCodesAreValid(t *testing.T) {
	for _, code := range []string{
		paginate.CodeInvalidConfig,
		paginate.CodeFetchFailed,
		paginate.CodeInvalidPage,
		paginate.CodeBadLink,
		paginate.CodeCrossOriginLink,
	} {
		if err := faults.ValidateCode(code); err != nil {
			t.Errorf("%s: %v", code, err)
		}
	}
}

func TestLimitsZeroAndNegative(t *testing.T) {
	// A run with the default limits is not cut short by a small API.
	fetch := func(_ context.Context, req paginate.Request) (page, error) {
		if req.Index >= 3 {
			return page{}, nil
		}
		return page{Items: []string{"x"}, Bytes: 1, Cursor: fmt.Sprint(req.Index + 1)}, nil
	}
	res, err := paginate.Collect(context.Background(), paginate.Cursor{}, fetch,
		paginate.WithLimits(paginate.Limits{MaxDuration: time.Hour}))
	if err != nil || res.Reason != paginate.ReasonEmptyPage || len(res.Items) != 3 {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	for _, l := range []paginate.Limits{{MaxPages: -1}, {MaxBytes: -1}, {MaxDuration: -time.Second}} {
		if _, err := paginate.Collect(context.Background(), paginate.Cursor{}, fetch, paginate.WithLimits(l)); faults.CodeOf(err) != paginate.CodeInvalidConfig {
			t.Errorf("limits %+v: code = %s", l, faults.CodeOf(err))
		}
	}
}
