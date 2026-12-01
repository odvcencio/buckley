package security

import (
	"context"
	"errors"

	"github.com/golang-jwt/jwt/v5"
)

var (
	ErrInsufficientAuth = errors.New("insufficient authentication")
)

// Claims represents the authentication claims for an agent.
type Claims struct {
	AgentID      string   `json:"agent_id"`
	Capabilities []string `json:"capabilities"`
	jwt.RegisteredClaims
}

type claimsContextKey struct{}

// ContextWithClaims adds claims to context.
func ContextWithClaims(ctx context.Context, claims *Claims) context.Context {
	return context.WithValue(ctx, claimsContextKey{}, claims)
}

// ClaimsFromContext extracts claims from context.
func ClaimsFromContext(ctx context.Context) (*Claims, bool) {
	claims, ok := ctx.Value(claimsContextKey{}).(*Claims)
	return claims, ok
}
