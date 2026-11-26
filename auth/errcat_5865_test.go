package auth_test

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/inxpired/hexago-runtime/auth"
	"github.com/inxpired/hexago-runtime/errcat"
	"github.com/inxpired/hexago-runtime/grpcerr"
	"github.com/inxpired/hexago-runtime/httperr"
)

// Each sentinel carries the category the transport adapters read, and a
// configuration error stays internal with the fixed message (#5865).
func TestSentinelCategories_5865(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		category errcat.Category
		http     int
		grpc     codes.Code
	}{
		{"invalid credentials", auth.ErrInvalidCredentials, errcat.Unauthorized, http.StatusUnauthorized, codes.Unauthenticated},
		{"invalid token", auth.ErrInvalidToken, errcat.Unauthorized, http.StatusUnauthorized, codes.Unauthenticated},
		{"expired token", auth.ErrExpiredToken, errcat.Unauthorized, http.StatusUnauthorized, codes.Unauthenticated},
		{"missing subject", auth.ErrMissingSubject, errcat.Unauthorized, http.StatusUnauthorized, codes.Unauthenticated},
		{"password too long", auth.ErrPasswordTooLong, errcat.BadRequest, http.StatusBadRequest, codes.InvalidArgument},
		{"insecure secret", auth.ErrInsecureSecret, errcat.Internal, http.StatusInternalServerError, codes.Internal},
		{"invalid ttl", auth.ErrInvalidTTL, errcat.Internal, http.StatusInternalServerError, codes.Internal},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wrapped := fmt.Errorf("login: %w", tc.err)
			if !errors.Is(wrapped, tc.err) {
				t.Errorf("errors.Is lost the sentinel through a %%w wrap")
			}
			want := tc.err.Error()
			if tc.category == errcat.Internal {
				want = "internal server error"
			}
			for _, err := range []error{tc.err, wrapped} {
				if got := errcat.CategoryOf(err); got != tc.category {
					t.Errorf("CategoryOf(%v) = %s, want %s", err, got, tc.category)
				}
				if got := httperr.Status(err); got != tc.http {
					t.Errorf("httperr.Status(%v) = %d, want %d", err, got, tc.http)
				}
				// The prefixed wrap is never sent: the message is the sentinel's own.
				if got := httperr.Message(err); got != want {
					t.Errorf("httperr.Message(%v) = %q, want %q", err, got, want)
				}
				st, _ := status.FromError(grpcerr.Status(err))
				if st.Code() != tc.grpc || st.Message() != want {
					t.Errorf("grpcerr.Status(%v) = %s %q, want %s %q", err, st.Code(), st.Message(), tc.grpc, want)
				}
			}
		})
	}
}

// The sentinels stay distinct values: errors.Is must not match one against
// another that shares its category.
func TestSentinelIdentity_5865(t *testing.T) {
	all := []error{
		auth.ErrInvalidCredentials, auth.ErrPasswordTooLong, auth.ErrInvalidToken, auth.ErrExpiredToken,
		auth.ErrMissingSubject, auth.ErrInsecureSecret, auth.ErrInvalidTTL,
	}
	for i, a := range all {
		for j, b := range all {
			if got := errors.Is(a, b); got != (i == j) {
				t.Errorf("errors.Is(%v, %v) = %t", a, b, got)
			}
		}
	}
}

// The functions return the sentinels themselves, so an == comparison a caller
// already has keeps working.
func TestFunctionsReturnTheSentinels_5865(t *testing.T) {
	secret := []byte(strings.Repeat("k", 32))
	long := strings.Repeat("p", auth.MaxPasswordLen+1)

	_, hashErr := auth.HashPassword(long)
	_, parseErr := auth.ParseToken("not-a-token", secret)
	_, signSubjectErr := auth.SignToken("", secret, time.Minute)
	_, signSecretErr := auth.SignToken("u1", []byte("short"), time.Minute)
	_, _, _, refreshErr := auth.IssueRefreshToken("u1", -time.Second)

	for _, tc := range []struct {
		name      string
		got, want error
	}{
		{"HashPassword", hashErr, auth.ErrPasswordTooLong},
		{"VerifyPassword", auth.VerifyPassword("x", "bad"), auth.ErrInvalidCredentials},
		{"ParseToken", parseErr, auth.ErrInvalidToken},
		{"SignToken empty subject", signSubjectErr, auth.ErrMissingSubject},
		{"SignToken short secret", signSecretErr, auth.ErrInsecureSecret},
		{"IssueRefreshToken", refreshErr, auth.ErrInvalidTTL},
	} {
		// errors.Is with nothing left to unwrap: the value is the sentinel,
		// not a wrap of it.
		if !errors.Is(tc.got, tc.want) || errors.Unwrap(tc.got) != nil {
			t.Errorf("%s returned %v, want the sentinel %v itself", tc.name, tc.got, tc.want)
		}
	}
}
