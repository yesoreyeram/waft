package paginate_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/yesoreyeram/waft/faults"
	"github.com/yesoreyeram/waft/paginate"
)

func linkResp(v string) paginate.Response {
	return paginate.Response{Count: 1, Header: http.Header{"Link": {v}}}
}

func TestLinkAnchoredNextIgnored(t *testing.T) {
	l, err := paginate.NewLink("https://api.example.com/items")
	if err != nil {
		t.Fatal(err)
	}
	_, ok, err := l.Next(l.First(), linkResp(`</other?page=2>; rel="next"; anchor="/other"`))
	if err != nil || ok {
		t.Fatalf("anchored next link followed: ok=%v err=%v", ok, err)
	}
}

func TestLinkOnlyFirstRelCounts(t *testing.T) {
	l, _ := paginate.NewLink("https://api.example.com/items")
	if _, ok, _ := l.Next(l.First(), linkResp(`</previous>; rel="prev"; rel="next"`)); ok {
		t.Fatal("a later rel parameter changed the relation")
	}
	if _, ok, _ := l.Next(l.First(), linkResp(`</n>; rel="next"; rel="prev"`)); !ok {
		t.Fatal("first rel=next was ignored")
	}
}

func TestCollectRejectsZeroLinkStrategy(t *testing.T) {
	calls := 0
	fetch := func(ctx context.Context, req paginate.Request) (paginate.Page[int], error) {
		calls++
		return paginate.Page[int]{}, nil
	}
	for _, s := range []paginate.Strategy{&paginate.Link{}, (*paginate.Link)(nil)} {
		_, err := paginate.Collect(context.Background(), s, fetch)
		if faults.CodeOf(err) != paginate.CodeInvalidConfig {
			t.Fatalf("got %v, want %s", err, paginate.CodeInvalidConfig)
		}
	}
	if calls != 0 {
		t.Fatalf("fetch called %d times for an invalid strategy", calls)
	}
}

func TestCollectCancelAfterFinalPageReportsCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fetch := func(ctx context.Context, req paginate.Request) (paginate.Page[int], error) {
		cancel() // cancelled during a successful final fetch
		return paginate.Page[int]{Items: []int{1}, Bytes: 1}, nil
	}
	s := paginate.Offset{}
	_, err := paginate.Collect(ctx, s, fetch)
	if err == nil || faults.CodeOf(err) == "" {
		t.Fatalf("cancellation hidden by successful final page: err=%v", err)
	}
}
