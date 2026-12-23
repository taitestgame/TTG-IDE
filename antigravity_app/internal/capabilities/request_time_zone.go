package capabilities

import (
	"context"
	"fmt"
	"strings"
	"time"
)

type requestTimeZoneKey struct{}

// WithRequestTimeZone binds the validated desktop zone to one request.
func WithRequestTimeZone(ctx context.Context, name string) (context.Context, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return ctx, nil
	}
	if len(name) > 100 || name != "UTC" && !strings.Contains(name, "/") {
		return ctx, fmt.Errorf("invalid request time zone %q", name)
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return ctx, fmt.Errorf("invalid request time zone %q: %w", name, err)
	}
	return context.WithValue(ctx, requestTimeZoneKey{}, loc), nil
}

func RequestTimeZone(ctx context.Context) *time.Location {
	loc, _ := ctx.Value(requestTimeZoneKey{}).(*time.Location)
	if loc == nil {
		return time.Local
	}
	return loc
}
