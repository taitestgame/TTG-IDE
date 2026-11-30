package capabilities

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
)

// Host-only typed argv/environment port into the existing managed terminal.
// Model JSON cannot select this context. It adds neither a process executor nor
// a shell protocol. Experiments use exact argv and an explicit environment.
type managedProcessKey struct{}
type managedProcessSpec struct {
	argv, env []string
	root      string
}

func WithManagedProcess(ctx context.Context, argv, environment []string, root string) (context.Context, error) {
	if len(argv) == 0 || argv[0] == "" || root == "" {
		return nil, fmt.Errorf("managed process requires argv and working directory")
	}
	for _, v := range argv {
		if strings.ContainsRune(v, 0) {
			return nil, fmt.Errorf("invalid argv")
		}
	}
	for _, v := range environment {
		if at := strings.IndexByte(v, '='); at <= 0 || strings.ContainsRune(v, 0) {
			return nil, fmt.Errorf("invalid environment")
		}
	}
	path, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	return context.WithValue(ctx, managedProcessKey{}, managedProcessSpec{append([]string(nil), argv...), append([]string(nil), environment...), CanonicalFileTarget(path)}), nil
}
func ManagedProcessFromContext(ctx context.Context) (argv, environment []string, root string, ok bool) {
	s, ok := ctx.Value(managedProcessKey{}).(managedProcessSpec)
	if !ok {
		return nil, nil, "", false
	}
	return append([]string(nil), s.argv...), append([]string(nil), s.env...), s.root, true
}
