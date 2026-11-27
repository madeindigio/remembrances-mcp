// Package team implements the OSS team mode core: one shared memory for
// everyone who holds a valid team token (Stream B of
// docs/plans/surrealdb-4-and-team-mode.md).
//
// There are no roles, ACLs or per-user filtering here. A valid token maps to
// one fixed principal: the team org, the team scope as the only read scope and
// as the write scope, and a per-token app_user used for attribution only.
// Fine-grained permissions are the commercial AlchemAI Mem module's job.
//
// # Credentials
//
// Member tokens look like rmt_<id>_<secret> and invite codes like
// rmi_<id>_<secret>. The id is public: it is the record key, it is what logs,
// created_by and the audit trail carry, and it is how a credential is looked up
// without a scan. The secret is 32 random bytes, base64url encoded, and is
// never stored: only its SHA-256 digest is, and the comparison is constant
// time. A secret is returned exactly once, by the call that mints it.
package team

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// Credential prefixes. They make a leaked secret recognisable to secret
// scanners and let the auth provider tell a team token from another bearer.
const (
	TokenPrefix  = "rmt_"
	InvitePrefix = "rmi_"
)

// secretBytes is the entropy of a secret: 256 bits.
const secretBytes = 32

// idBytes is the entropy of a public id. Ten bytes render as sixteen base32
// characters, all valid in a SurrealDB record key and in a principal id.
const idBytes = 10

// idEncoding renders ids in lowercase base32 without padding, so an id is
// always [a-z2-7]+: no underscore, which keeps <id>_<secret> unambiguous.
var idEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// ErrMalformed reports a string that is not a well-formed team credential.
var ErrMalformed = errors.New("team: malformed credential")

// credential is a parsed rmt_ or rmi_ string.
type credential struct {
	id     string
	secret string
}

// newCredential mints a fresh id and secret and renders the full credential
// string with the given prefix.
func newCredential(prefix string) (credential, string, error) {
	id, err := newID()
	if err != nil {
		return credential{}, "", err
	}
	raw := make([]byte, secretBytes)
	if _, err := rand.Read(raw); err != nil {
		return credential{}, "", fmt.Errorf("team: reading random secret: %w", err)
	}
	c := credential{id: id, secret: base64.RawURLEncoding.EncodeToString(raw)}
	return c, prefix + c.id + "_" + c.secret, nil
}

// newID returns a fresh public id.
func newID() (string, error) {
	raw := make([]byte, idBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("team: reading random id: %w", err)
	}
	return strings.ToLower(idEncoding.EncodeToString(raw)), nil
}

// parseCredential splits a credential string. It checks the shape only: a
// well-formed credential can still be unknown, revoked or expired.
func parseCredential(prefix, s string) (credential, error) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(s), prefix)
	if !ok {
		return credential{}, ErrMalformed
	}
	id, secret, ok := strings.Cut(rest, "_")
	if !ok || !validID(id) {
		return credential{}, ErrMalformed
	}
	decoded, err := base64.RawURLEncoding.DecodeString(secret)
	if err != nil || len(decoded) != secretBytes {
		return credential{}, ErrMalformed
	}
	return credential{id: id, secret: secret}, nil
}

// validID reports whether s has the shape newID produces. It is what makes it
// safe to splice an id into a record id string.
func validID(s string) bool {
	if len(s) != idEncoding.EncodedLen(idBytes) {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z') && !(r >= '2' && r <= '7') {
			return false
		}
	}
	return true
}

// hashSecret returns the hex SHA-256 digest that is stored for a secret.
func hashSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// dummyHash is compared against when a credential id is unknown, so a miss
// costs the same comparison as a hit with a wrong secret.
var dummyHash = hashSecret("remembrances-team-mode-unknown-credential")

// secretMatches compares the digest of secret with a stored digest in
// constant time. An empty stored digest never matches.
func secretMatches(secret, storedHash string) bool {
	got := hashSecret(secret)
	if storedHash == "" {
		subtle.ConstantTimeCompare([]byte(got), []byte(dummyHash))
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(storedHash)) == 1
}

// TokenID returns the public id of a member token string, or "" when the
// string is not a well-formed token. It never returns any part of the secret,
// so its result is safe to log.
func TokenID(token string) string {
	c, err := parseCredential(TokenPrefix, token)
	if err != nil {
		return ""
	}
	return c.id
}

// LooksLikeToken reports whether a bearer value carries the team token prefix.
func LooksLikeToken(s string) bool {
	return strings.HasPrefix(strings.TrimSpace(s), TokenPrefix)
}
