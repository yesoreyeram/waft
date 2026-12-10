package paginate_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/yesoreyeram/waft/faults"
	"github.com/yesoreyeram/waft/paginate"
)

// Regression tests for the second review of the module (PR #74).

func TestLinkSameOriginEquivalentForms(t *testing.T) {
	l, _ := paginate.NewLink("https://api.example.com/items")
	for _, next := range []string{"https://API.example.com:443/items?page=2", "https://api.example.com/items?page=3"} {
		if _, ok, err := l.Next(l.First(), linkResp("<"+next+`>; rel="next"`)); !ok || err != nil {
			t.Fatalf("%s rejected: ok=%v err=%v", next, ok, err)
		}
	}
}

func TestLinkUnicodeHostNotFolded(t *testing.T) {
	l, _ := paginate.NewLink("https://σ.example/items")
	_, _, err := l.Next(l.First(), linkResp(`<https://ς.example/items?page=2>; rel="next"`))
	if faults.CodeOf(err) != paginate.CodeCrossOriginLink {
		t.Fatalf("got %v, want %s", err, paginate.CodeCrossOriginLink)
	}
}

func TestFragmentOnlyChangeIsRepeat(t *testing.T) {
	l, _ := paginate.NewLink("https://api.example.com/items")
	calls := 0
	fetch := func(ctx context.Context, req paginate.Request) (paginate.Page[int], error) {
		calls++
		return paginate.Page[int]{Items: []int{calls}, Bytes: 1,
			Header: http.Header{"Link": {`<https://api.example.com/items#page` + string(rune('0'+calls)) + `>; rel="next"`}}}, nil
	}
	res, err := paginate.Collect(context.Background(), l, fetch)
	if err != nil {
		t.Fatal(err)
	}
	if res.Reason != paginate.ReasonRepeatedCursor || calls != 1 {
		t.Fatalf("reason %v after %d fetches, want repeated_cursor after 1", res.Reason, calls)
	}
}

func TestCancelDuringFetchBeatsMaxBytes(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fetch := func(ctx context.Context, req paginate.Request) (paginate.Page[int], error) {
		cancel()
		return paginate.Page[int]{Items: []int{1}, Bytes: 1 << 20}, nil
	}
	_, err := paginate.Collect(ctx, paginate.Offset{}, fetch, paginate.WithLimits(paginate.Limits{MaxBytes: 10}))
	if err == nil {
		t.Fatal("cancellation reported as max_bytes with no error")
	}
}

// cancelNext cancels the caller's context inside Next and reports no next page.
type cancelNext struct{ cancel context.CancelFunc }

func (cancelNext) First() paginate.Request { return paginate.Request{} }
func (c cancelNext) Next(paginate.Request, paginate.Response) (paginate.Request, bool, error) {
	c.cancel()
	return paginate.Request{}, false, nil
}

func TestCancelInNextIsNotNoNext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fetch := func(ctx context.Context, req paginate.Request) (paginate.Page[int], error) {
		return paginate.Page[int]{Items: []int{1}, Bytes: 1}, nil
	}
	_, err := paginate.Collect(ctx, cancelNext{cancel}, fetch)
	if err == nil {
		t.Fatal("cancellation in Next reported as a complete run")
	}
}
