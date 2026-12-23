package capabilities

import (
	"context"
	"strings"
)

// DeveloperExecutionGrant is created by the workspace's desktop controls.
// Life also owns any jobs that outlive the turn that launched them.
type DeveloperExecutionGrant struct {
	Workspace string
	Life      context.Context
}

type developerExecutionKey struct{}
type developerCommandKey struct{}

func WithDeveloperExecution(ctx context.Context, grant DeveloperExecutionGrant) context.Context {
	return context.WithValue(ctx, developerExecutionKey{}, grant)
}

func DeveloperExecutionFor(ctx context.Context, workspace string) (DeveloperExecutionGrant, bool) {
	g, ok := ctx.Value(developerExecutionKey{}).(DeveloperExecutionGrant)
	return g, ok && g.Life != nil && workspace != "" && g.Workspace != "" &&
		strings.EqualFold(CanonicalFileTarget(g.Workspace), CanonicalFileTarget(workspace))
}

const DeveloperProcessBoundary = "trusted_developer_managed_job"

func WithDeveloperCommandAdmission(ctx context.Context) context.Context {
	return context.WithValue(ctx, developerCommandKey{}, true)
}

func DeveloperCommandAdmitted(ctx context.Context) bool {
	admitted, _ := ctx.Value(developerCommandKey{}).(bool)
	return admitted
}
