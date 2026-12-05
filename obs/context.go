package obs

import (
	"context"
	"log/slog"
	"slices"
)

// attrsKey is the context key for attributes added with [WithAttrs].
type attrsKey struct{}

// WithAttrs returns a copy of ctx that carries attrs in addition to the
// attributes already in ctx. An attribute replaces an earlier one with the
// same key. Loggers built with [NewLogger] or wrapped with
// [NewContextHandler] add these attributes to every record logged with the
// returned context.
//
// The attributes in ctx are never modified, so contexts can be shared
// between goroutines.
func WithAttrs(ctx context.Context, attrs ...slog.Attr) context.Context {
	if len(attrs) == 0 {
		return ctx
	}
	old := AttrsFrom(ctx)
	merged := make([]slog.Attr, 0, len(old)+len(attrs))
	for _, a := range old {
		if !slices.ContainsFunc(attrs, func(n slog.Attr) bool { return n.Key == a.Key }) {
			merged = append(merged, a)
		}
	}
	for i, a := range attrs {
		// Keep only the last of duplicate keys within attrs.
		if !slices.ContainsFunc(attrs[i+1:], func(n slog.Attr) bool { return n.Key == a.Key }) {
			merged = append(merged, a)
		}
	}
	return context.WithValue(ctx, attrsKey{}, merged)
}

// AttrsFrom returns the attributes carried by ctx, in the order they were
// added. It returns nil when ctx carries none. The returned slice is a copy
// and may be modified by the caller.
func AttrsFrom(ctx context.Context) []slog.Attr {
	attrs, _ := ctx.Value(attrsKey{}).([]slog.Attr)
	return slices.Clone(attrs)
}

// WithRunID returns a copy of ctx carrying the run id as [AttrRunID]. An
// empty id leaves ctx unchanged.
func WithRunID(ctx context.Context, id string) context.Context {
	return withString(ctx, AttrRunID, id)
}

// WithNodeID returns a copy of ctx carrying the node id as [AttrNodeID]. An
// empty id leaves ctx unchanged.
func WithNodeID(ctx context.Context, id string) context.Context {
	return withString(ctx, AttrNodeID, id)
}

// WithTenant returns a copy of ctx carrying the tenant as [AttrTenant]. An
// empty tenant leaves ctx unchanged.
func WithTenant(ctx context.Context, tenant string) context.Context {
	return withString(ctx, AttrTenant, tenant)
}

// WithCaller returns a copy of ctx carrying the caller identity as
// [AttrCaller]. Pass an identifier, never a credential. An empty caller
// leaves ctx unchanged.
func WithCaller(ctx context.Context, caller string) context.Context {
	return withString(ctx, AttrCaller, caller)
}

func withString(ctx context.Context, key, value string) context.Context {
	if value == "" {
		return ctx
	}
	return WithAttrs(ctx, slog.String(key, value))
}
