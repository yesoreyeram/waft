package paginate

// Strategy decides which page to request. It is called once per fetched page
// by [Collect]. The three value strategies [Cursor], [Offset] and [PageNumber]
// need no configuration; [Link] is built with [NewLink].
type Strategy interface {
	// First returns the request for the first page.
	First() Request
	// Next returns the request for the page after the one prev requested,
	// given the response to it. ok is false when prev was the last page. A
	// non-nil error ends the run.
	Next(prev Request, res Response) (next Request, ok bool, err error)
}

// Cursor pages with the opaque token each page returns. The API marks the last
// page by returning no token. The fetch function reads the token from the
// body or a header, and sends it back in [Request.Cursor].
type Cursor struct{}

// First returns the request for the first page, which has no cursor.
func (Cursor) First() Request { return Request{} }

// Next requests the cursor the page returned, or reports no next page when it
// returned none.
func (Cursor) Next(_ Request, res Response) (Request, bool, error) {
	if res.Cursor == "" {
		return Request{}, false, nil
	}
	return Request{Cursor: res.Cursor}, true, nil
}

// Offset pages by skipping the items already seen. The next offset is the
// previous offset plus the number of items returned, so an API that caps the
// page size is handled. The run ends at an empty page.
type Offset struct{}

// First returns the request for the first page, at offset 0.
func (Offset) First() Request { return Request{} }

// Next advances the offset by the number of items on the page, or reports no
// next page when the page is empty.
func (Offset) Next(prev Request, res Response) (Request, bool, error) {
	if res.Count == 0 {
		return Request{}, false, nil
	}
	return Request{Offset: prev.Offset + int64(res.Count)}, true, nil
}

// PageNumber pages by number, from 1. The run ends at an empty page, or at a
// limit.
type PageNumber struct{}

// First returns the request for page 1.
func (PageNumber) First() Request { return Request{Page: 1} }

// Next requests the page after prev, or reports no next page when the page is
// empty.
func (PageNumber) Next(prev Request, res Response) (Request, bool, error) {
	if res.Count == 0 {
		return Request{}, false, nil
	}
	return Request{Page: prev.Page + 1}, true, nil
}
