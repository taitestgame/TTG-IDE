package capabilities

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
)

type filePreconditionKey struct{}

func FileVersion(path string) (string, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return "MISSING", nil
	}
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(b)), nil
}
func WithFilePreconditions(ctx context.Context, versions map[string]string) context.Context {
	copy := map[string]string{}
	for path, version := range versions {
		copy[CanonicalFileTarget(path)] = version
	}
	return context.WithValue(ctx, filePreconditionKey{}, copy)
}
func CheckFilePrecondition(ctx context.Context, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	versions, ok := ctx.Value(filePreconditionKey{}).(map[string]string)
	if !ok {
		return nil
	}
	want, found := versions[CanonicalFileTarget(path)]
	if !found {
		return fmt.Errorf("FILE_TARGET_CHANGED: %s", path)
	}
	actual, err := FileVersion(path)
	if err != nil {
		return err
	}
	if actual != want {
		return fmt.Errorf("FILE_VERSION_CONFLICT: %s expected=%s actual=%s", path, want, actual)
	}
	return nil
}
