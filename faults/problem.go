package faults

import "net/http"

// ProblemContentType is the media type of a [Problem] serialised as JSON.
const ProblemContentType = "application/problem+json"

// Problem is an RFC 9457 problem details object. It is a plain value: build
// one with [NewProblem], adjust fields such as Type or Instance if needed,
// and encode it with [encoding/json] under [ProblemContentType].
type Problem struct {
	// Type is a URI reference that identifies the problem type. When
	// empty it is omitted, which RFC 9457 reads as "about:blank".
	Type string `json:"type,omitempty"`
	// Title is a short summary of the problem type. For "about:blank" it
	// is the HTTP status phrase.
	Title string `json:"title,omitempty"`
	// Status is the HTTP status code.
	Status int `json:"status,omitempty"`
	// Detail is the client-safe explanation of this occurrence.
	Detail string `json:"detail,omitempty"`
	// Instance is a URI reference that identifies this occurrence.
	Instance string `json:"instance,omitempty"`
	// Code is the stable error code, an extension member.
	Code string `json:"code,omitempty"`
}

// NewProblem returns the problem details for err. Status comes from
// [HTTPStatus], Title is the status phrase, Detail is [PublicMessage] and
// Code is [CodeOf]. Type is left empty ("about:blank"). Nothing internal
// (detail, cause, attributes) is included. Pass a non-nil error.
func NewProblem(err error) Problem {
	status := CategoryOf(err).HTTPStatus()
	return Problem{
		Title:  http.StatusText(status),
		Status: status,
		Detail: PublicMessage(err),
		Code:   CodeOf(err),
	}
}
