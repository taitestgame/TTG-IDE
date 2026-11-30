package agent

import "context"

type ideDelegationRequiredKey struct{}

// Adds an evidence requirement, never permission to call a tool or mutate files.
func WithIDEDelegationRequired(ctx context.Context) context.Context {
	return context.WithValue(WithActionRequired(ctx, true), ideDelegationRequiredKey{}, true)
}

func requireIDEDelegation(ctx context.Context) bool {
	value, _ := ctx.Value(ideDelegationRequiredKey{}).(bool)
	return value
}
