package frame

import (
	"fmt"
	"time"
)

// Role is the semantic role of a field.
type Role string

// Roles a field can have.
const (
	RoleTime      Role = "time"
	RoleDimension Role = "dimension"
	RoleMetric    Role = "metric"
)

// Classification is the data classification of a field. Policy and
// redaction use it to block or mask sensitive columns.
type Classification string

// Classifications, from least to most sensitive.
const (
	ClassPublic       Classification = "public"
	ClassInternal     Classification = "internal"
	ClassConfidential Classification = "confidential"
	ClassPII          Classification = "pii"
)

// MoreSensitive returns the more sensitive of two classifications, for
// combining fields that hold data from several sources. The order is: unset
// (""), public, internal, confidential, pii, then any other value. Unknown
// values rank highest, so a classification this package does not know is
// never downgraded; between two unknown values, a is kept.
func MoreSensitive(a, b Classification) Classification {
	if sensitivity(b) > sensitivity(a) {
		return b
	}
	return a
}

func sensitivity(c Classification) int {
	switch c {
	case "":
		return 0
	case ClassPublic:
		return 1
	case ClassInternal:
		return 2
	case ClassConfidential:
		return 3
	case ClassPII:
		return 4
	}
	return 5
}

// FieldMeta describes the meaning of a field. All fields are optional.
type FieldMeta struct {
	Unit           string         `json:"unit,omitempty"`           // for example "currency:USD", "ms", "bytes"
	Role           Role           `json:"role,omitempty"`           // time, dimension or metric
	Entity         string         `json:"entity,omitempty"`         // entity the values identify, for example "customer"
	Classification Classification `json:"classification,omitempty"` // data classification
	DisplayName    string         `json:"displayName,omitempty"`    // human-friendly name
	Origin         string         `json:"origin,omitempty"`         // where the values came from, for example a JSON path
}

// Status says how far the data in a frame can be trusted.
// Statuses are ordered from best to worst.
type Status uint8

// Statuses, from best to worst. The zero value is StatusComplete.
const (
	StatusComplete  Status = iota // everything requested arrived
	StatusStale                   // served from cache; Meta.AsOf says how old
	StatusPartial                 // some sources or pages failed; what arrived is kept
	StatusTruncated               // a row or byte cap stopped reading
	StatusFailed                  // no usable data; the reasons hold the cause
)

var statusNames = [...]string{"complete", "stale", "partial", "truncated", "failed"}

// String returns the lower-case name of the status.
func (s Status) String() string {
	if int(s) < len(statusNames) {
		return statusNames[s]
	}
	return fmt.Sprintf("status(%d)", s)
}

// MarshalText implements encoding.TextMarshaler.
func (s Status) MarshalText() ([]byte, error) {
	if int(s) >= len(statusNames) {
		return nil, fmt.Errorf("%w: status %d", ErrInvalid, s)
	}
	return []byte(s.String()), nil
}

var errUnknownStatus = fmt.Errorf("%w: unknown status", ErrInvalid)

// UnmarshalText implements encoding.TextUnmarshaler. Its error does not
// quote b, which may be untrusted input.
func (s *Status) UnmarshalText(b []byte) error {
	for i, n := range statusNames {
		if n == string(b) {
			*s = Status(i)
			return nil
		}
	}
	return errUnknownStatus
}

// Worse returns the worse of two statuses.
func Worse(a, b Status) Status {
	if b > a {
		return b
	}
	return a
}

// Reason explains why a frame is not complete, or warns about something
// that happened while it was built.
type Reason struct {
	Code    string `json:"code"`              // stable code, for example "row_cap"
	Message string `json:"message,omitempty"` // human-readable; must not contain secrets
	Node    string `json:"node,omitempty"`    // workflow node or source that raised it
	Count   int    `json:"count,omitempty"`   // how many times it happened, when relevant
}

// Stats are counters about how a frame was produced.
type Stats struct {
	Rows     int           `json:"rows"`
	Bytes    int64         `json:"bytes"`              // estimated in-memory size
	Pages    int           `json:"pages,omitempty"`    // pages read from sources
	Requests int           `json:"requests,omitempty"` // requests made to sources
	Duration time.Duration `json:"durationNs,omitempty"`
	CacheHit bool          `json:"cacheHit,omitempty"`
}

// Source identifies where data came from.
type Source struct {
	Connector    string    `json:"connector,omitempty"`    // connector uid
	Version      string    `json:"version,omitempty"`      // connector version
	Operation    string    `json:"operation,omitempty"`    // operation or query name
	CredentialID string    `json:"credentialId,omitempty"` // credential id, never the secret
	FetchedAt    time.Time `json:"fetchedAt,omitzero"`
}

// Shape is a hint about how the frame is organised.
type Shape string

// Shapes a frame can have.
const (
	ShapeTable          Shape = "table"
	ShapeTimeSeriesLong Shape = "timeseries-long"
	ShapeTimeSeriesWide Shape = "timeseries-wide"
	ShapeLogs           Shape = "logs"
)

// Meta describes the result a frame holds.
type Meta struct {
	Status  Status    `json:"status"`
	Reasons []Reason  `json:"reasons,omitempty"`
	Stats   Stats     `json:"stats"`
	Lineage []Source  `json:"lineage,omitempty"`
	AsOf    time.Time `json:"asOf,omitzero"` // when the data was true
	Shape   Shape     `json:"shape,omitempty"`
}

// check reports metadata the wire format cannot carry exactly: an unknown
// status, strings that are not valid UTF-8 and times outside years 0 to
// 9999. Errors name the part, never its value.
func (m Meta) check() error {
	if m.Status > StatusFailed {
		return fmt.Errorf("%w: meta: unknown status", ErrInvalid)
	}
	if !validUTF8(string(m.Shape)) {
		return fmt.Errorf("%w: meta.shape is not valid UTF-8", ErrInvalid)
	}
	if !validTime(m.AsOf) {
		return fmt.Errorf("%w: meta.asOf is outside years 0 to 9999", ErrInvalid)
	}
	for i, r := range m.Reasons {
		if !validUTF8(r.Code, r.Message, r.Node) {
			return fmt.Errorf("%w: meta.reasons[%d] is not valid UTF-8", ErrInvalid, i)
		}
	}
	for i, s := range m.Lineage {
		if !validUTF8(s.Connector, s.Version, s.Operation, s.CredentialID) {
			return fmt.Errorf("%w: meta.lineage[%d] is not valid UTF-8", ErrInvalid, i)
		}
		if !validTime(s.FetchedAt) {
			return fmt.Errorf("%w: meta.lineage[%d].fetchedAt is outside years 0 to 9999", ErrInvalid, i)
		}
	}
	return nil
}

// wire returns a copy of m with its times as the wire format writes them
// (see [wireTime]); m itself is not changed.
func (m Meta) wire() Meta {
	m = m.clone()
	m.AsOf = wireTime(m.AsOf)
	for i := range m.Lineage {
		m.Lineage[i].FetchedAt = wireTime(m.Lineage[i].FetchedAt)
	}
	return m
}

// clone returns a deep copy of m, so frames never share mutable slices.
func (m Meta) clone() Meta {
	m.Reasons = append([]Reason(nil), m.Reasons...)
	m.Lineage = append([]Source(nil), m.Lineage...)
	return m
}

// entryOverhead is the fixed size [Collect] counts for each batch, field,
// reason and source.
const entryOverhead = 64

// overhead estimates the memory f holds besides its cells, for [Collect]'s
// byte budget: a fixed overhead, the frame name, each field with its name
// and metadata strings (its type is in the fixed part), and the metadata:
// the shape and each reason and source with its strings. It is the one
// place that sizes a batch: every string and slice of Frame, FieldMeta and
// Meta must be counted here. It does not allocate.
func (f *Frame) overhead() int64 {
	m := f.meta
	n := int64(entryOverhead + len(f.name) + len(m.Shape))
	for _, fd := range f.fields {
		fm := fd.meta
		n += int64(entryOverhead + len(fd.name) + len(fm.Unit) + len(fm.Role) + len(fm.Entity) +
			len(fm.Classification) + len(fm.DisplayName) + len(fm.Origin))
	}
	for _, r := range m.Reasons {
		n += int64(entryOverhead + len(r.Code) + len(r.Message) + len(r.Node))
	}
	for _, s := range m.Lineage {
		n += int64(entryOverhead + len(s.Connector) + len(s.Version) + len(s.Operation) + len(s.CredentialID))
	}
	return n
}

// MergeMeta combines the metadata of frames that are combined into one.
//
//   - Status is the worst status.
//   - Reasons and lineage are concatenated in order; duplicate sources are
//     dropped. Sources are duplicates when their strings are equal and
//     their FetchedAt times are the same instant, whatever their location
//     or monotonic clock reading; the first one is kept.
//   - Rows, bytes, pages, requests and duration are summed.
//   - CacheHit is true only if every input was a cache hit.
//   - AsOf is the oldest non-zero AsOf, so stale data is never hidden.
//   - Shape is kept if all inputs agree, otherwise it is ShapeTable.
func MergeMeta(metas ...Meta) Meta {
	var out Meta
	if len(metas) == 0 {
		return out
	}
	cacheHit := true
	out.Shape = metas[0].Shape
	seen := map[Source]bool{} // keyed by sourceKey
	for _, m := range metas {
		out.Status = Worse(out.Status, m.Status)
		out.Reasons = append(out.Reasons, m.Reasons...)
		for _, s := range m.Lineage {
			if k := sourceKey(s); !seen[k] {
				seen[k] = true
				out.Lineage = append(out.Lineage, s)
			}
		}
		out.Stats.Rows += m.Stats.Rows
		out.Stats.Bytes += m.Stats.Bytes
		out.Stats.Pages += m.Stats.Pages
		out.Stats.Requests += m.Stats.Requests
		out.Stats.Duration += m.Stats.Duration
		cacheHit = cacheHit && m.Stats.CacheHit
		if !m.AsOf.IsZero() && (out.AsOf.IsZero() || m.AsOf.Before(out.AsOf)) {
			out.AsOf = m.AsOf
		}
		if m.Shape != out.Shape {
			out.Shape = ShapeTable
		}
	}
	out.Stats.CacheHit = cacheHit
	return out
}

// sourceKey returns s with FetchedAt in one representation per instant
// (UTC, without a monotonic reading), so == on keys compares instants as
// [time.Time.Equal] does.
func sourceKey(s Source) Source {
	s.FetchedAt = s.FetchedAt.Round(0).UTC()
	return s
}
