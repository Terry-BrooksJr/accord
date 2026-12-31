package providers

import (
	"accord/services/webhook-gateway/internal/signatures"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"github.com/stripe/stripe-go/v87"
	"github.com/stripe/stripe-go/v87/webhook"
	"log/slog"
	"net/http"
	"time"
    "crypto/ecdsa"
    "crypto/elliptic"
    "crypto/sha256"
    "crypto/subtle"
    "encoding/base64"
    "encoding/hex"
    "errors"
    "fmt"
    "math/big"
    "strings"

    plaid "github.com/plaid/plaid-go/v51"
    plaidclient "github.com/plaid/plaid-go/v51/client"
    "github.com/golang-jwt/jwt/v4"
)

// ErrMissingStripeSignature is raised when an incoming HTTP Request's headers has a nil value in or  missing the `Stripe-Signature`. TODO: U
// This error is used in downstream conditional logic and modifies the rejection instatiatioin prior to persisting it in Rejection Log Repositiory.
var ErrMissingInvalidPlaidSecret = errors.New("missing plaid signature\n")
var ErrMissingInvalidAPIHost = errors.New("invalid API host\n")
var ErrMissingInvalidClientID = errors.New("missing plaid signature\n")

// PlaidVerifier verifies Plaid webhook signatures.
type PlaidVerifier struct {
	// ClientID is the unique idenfiter for the account
	ClientID     string
	// PlaidSecret is the a private credentialt that allows access to the account
	PlaidSecret  string
	//APIHost is the URL for the Plaid Enviornment. Either Sandbox or Production
	APIHost string
	MaxTime time.Duration
	JWKCache map[string]plaid.JwkPublicKey
}


func jwkToECDSAPublicKey(jwk *plaid.JwkPublicKey) (*ecdsa.PublicKey, error) {
    if jwk == nil || jwk.X == "" || jwk.Y == "" ||
        jwk.Kty != "EC" || jwk.Crv != "P-256" {
        return nil, errors.New("invalid/unsupported JWK")
    }
    xBytes, err := base64.RawURLEncoding.DecodeString(jwk.X)
    if err != nil {
        return nil, fmt.Errorf("decode x: %w", err)
    }
    yBytes, err := base64.RawURLEncoding.DecodeString(jwk.Y)
    if err != nil {
        return nil, fmt.Errorf("decode y: %w", err)
    }
    return &ecdsa.PublicKey{
        Curve: elliptic.P256(),
        X:     new(big.Int).SetBytes(xBytes),
        Y:     new(big.Int).SetBytes(yBytes),
    }, nil
}

func (pv *PlaidVerifier) Verify(
	ctx context.Context,
	headers http.Header,
	body []byte,
) (signatures.VerifiedEvent, error){
	token := headers.Get("Plaid-Verification")
	if token == " " {
		slog.ErrorContext(ctx, "stripe-signature not in headers")
		return signatures.VerifiedEvent{}, ErrMissingInvalidPlaidSecret
	}
	parser := jwt.Parser{}
    unverified, _, err := parser.ParseUnverified(token, jwt.MapClaims{})
    if err != nil {
        return signatures.VerifiedEvent{}, fmt.Errorf("parse unverified token: %w", err)
    }
    if unverified.Method.Alg() != jwt.SigningMethodES256.Alg() {
        return signatures.VerifiedEvent{}, fmt.Errorf("unexpected alg %q (want ES256)", unverified.Method.Alg())
    }
    kid, _ := unverified.Header["kid"].(string)
    if kid == "" {
        return signatures.VerifiedEvent{}, errors.New("missing kid in JWT header")
    }

    jwk, err := getJWK(ctx, client, kid)
    if err != nil {
        return false, fmt.Errorf("get JWK: %w", err)
    }
    pubKey, err := jwkToECDSAPublicKey(jwk)
    if err != nil {
        return false, fmt.Errorf("jwk->ecdsa: %w", err)
    }
}
