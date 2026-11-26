package httperr_test

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/inxpired/hexago-runtime/errcat"
	"github.com/inxpired/hexago-runtime/httperr"
)

// A peer-drop EOF joined with a categorised sentinel is a transport failure:
// errcat decides (503), not the body-decode EOF sniff (#5115).
func TestStatus_JoinedUnavailableEOF_Is503_5115(t *testing.T) {
	unavailable := errcat.New("service unavailable", errcat.Unavailable)
	cases := map[string]error{
		"join url.Error EOF": errors.Join(unavailable, &url.Error{Op: "Get", URL: "http://peer", Err: io.EOF}),
		"join bare EOF":      errors.Join(unavailable, io.EOF),
		"join unexpected":    errors.Join(unavailable, io.ErrUnexpectedEOF),
	}
	for name, err := range cases {
		t.Run(name, func(t *testing.T) {
			if got := httperr.Status(err); got != http.StatusServiceUnavailable {
				t.Fatalf("Status = %d, want 503", got)
			}
			rec := httptest.NewRecorder()
			httperr.Write(rec, err)
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("Write code = %d, want 503", rec.Code)
			}
			if strings.Contains(rec.Body.String(), "request body required") || strings.Contains(rec.Body.String(), "peer") {
				t.Fatalf("body blames client or leaks host: %q", rec.Body.String())
			}
		})
	}
	// Uncategorised EOF stays a client body error.
	if got := httperr.Status(io.EOF); got != http.StatusBadRequest {
		t.Fatalf("bare EOF Status = %d, want 400", got)
	}
}

// WrapServerData(EOF/JSON) is a 500 with a server-fault body, not a message
// blaming the client's request body (#5428).
func TestWrite_ServerDataErrorBodyDoesNotBlameClient_5428(t *testing.T) {
	cases := map[string]error{
		"eof":        httperr.WrapServerData(io.EOF),
		"unexpected": httperr.WrapServerData(io.ErrUnexpectedEOF),
		"syntax":     httperr.WrapServerData(&json.SyntaxError{}),
		"type":       httperr.WrapServerData(&json.UnmarshalTypeError{Value: "string", Field: "id"}),
	}
	for name, err := range cases {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			httperr.Write(rec, err)
			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("code = %d, want 500", rec.Code)
			}
			b := rec.Body.String()
			if !strings.Contains(b, "internal server error") || strings.Contains(b, "request body") || strings.Contains(b, "invalid JSON") || strings.Contains(b, "type mismatch") {
				t.Fatalf("body = %q, want internal server error", b)
			}
		})
	}
}
