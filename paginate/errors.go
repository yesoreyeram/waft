package paginate

import "github.com/yesoreyeram/waft/faults"

// Codes of the errors this package returns. They are part of the public
// contract and never change meaning once released. Errors never include a
// cursor value, a URL or a credential.
const (
	// CodeInvalidConfig is returned for a nil strategy or fetch function, a
	// negative limit, or a [Link] built without [NewLink]. Category
	// [faults.Invalid].
	CodeInvalidConfig = "paginate.invalid_config"
	// CodeFetchFailed wraps an error from the fetch function. The category is
	// the one faults gives the original error, and the original error is the
	// cause.
	CodeFetchFailed = "paginate.fetch_failed"
	// CodeInvalidPage is returned when a page reports a negative size. Category
	// [faults.Internal], since it is a bug in the fetch function.
	CodeInvalidPage = "paginate.invalid_page"
	// CodeBadLink is returned for a Link header that does not parse, or a
	// next link that is not a valid URL. Category [faults.Permanent].
	CodeBadLink = "paginate.bad_link"
	// CodeCrossOriginLink is returned when a next link points to another
	// scheme, host or port than the first request, so the run does not follow
	// it. Category [faults.Policy].
	CodeCrossOriginLink = "paginate.cross_origin_link"
)

func invalidConfig(detail string) error {
	return faults.New(faults.Invalid, CodeInvalidConfig, "The pagination settings are invalid.").
		WithDetail(detail)
}

func invalidPage() error {
	return faults.New(faults.Internal, CodeInvalidPage, "A page reported an invalid size.").
		WithDetail("negative Page.Bytes")
}

func badLink(detail string) error {
	return faults.New(faults.Permanent, CodeBadLink, "The Link header is malformed.").
		WithDetail(detail)
}
