package domain

import "context"

type operatingSessionKey struct{}

func WithOperatingSessionHash(ctx context.Context, hash string) context.Context {
	return context.WithValue(ctx, operatingSessionKey{}, hash)
}
func OperatingSessionHash(ctx context.Context) string {
	v, _ := ctx.Value(operatingSessionKey{}).(string)
	return v
}
