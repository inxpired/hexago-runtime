package httperr_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/inxpired/hexago-runtime/errcat"
	"github.com/inxpired/hexago-runtime/httperr"
)

// A strconv, time-parse or unknown-field error keeps status 400, and the body
// is a fixed sentence: no wrap prefix, no parsed value, no field name (#5866).
func TestWrite_ParseFailuresSendAGenericMessage_5866(t *testing.T) {
	_, atoiErr := strconv.Atoi("SECRETVALUE")
	_, boolErr := strconv.ParseBool("SECRETVALUE")
	_, floatErr := strconv.ParseFloat("SECRETVALUE", 64)
	_, uintErr := strconv.ParseUint("SECRETVALUE", 10, 8)
	_, timeErr := time.Parse(time.RFC3339, "SECRETVALUE")

	var body struct {
		When time.Time `json:"when"`
	}
	jsonTimeErr := json.Unmarshal([]byte(`{"when":"SECRETVALUE"}`), &body)

	dec := json.NewDecoder(strings.NewReader(`{"SECRETVALUE":1}`))
	dec.DisallowUnknownFields()
	unknownErr := dec.Decode(&struct{}{})

	categorised := errcat.New("SECRETPREFIX: bad input", errcat.BadRequest)

	const (
		number  = "invalid number in request"
		boolean = "invalid boolean in request"
		when    = "invalid date or time in request"
		unknown = "unknown field in request body"
	)
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"atoi", atoiErr, number},
		{"wrapped atoi", fmt.Errorf("SECRETPREFIX tenant 42: %w", atoiErr), number},
		{"parse float", floatErr, number},
		{"parse uint", uintErr, number},
		{"parse bool", boolErr, boolean},
		{"wrapped parse bool", fmt.Errorf("SECRETPREFIX: %w", boolErr), boolean},
		{"time", timeErr, when},
		{"wrapped time", fmt.Errorf("SECRETPREFIX: %w", timeErr), when},
		{"time from a JSON body", jsonTimeErr, when},
		{"unknown field", unknownErr, unknown},
		{"wrapped unknown field", fmt.Errorf("SECRETPREFIX: %w", unknownErr), unknown},
		{"joined unknown field", errors.Join(errors.New("SECRETPREFIX"), unknownErr), unknown},
		{"joined with a categorised sentinel", errors.Join(categorised, atoiErr), number},
		{"two wraps with a categorised sentinel", fmt.Errorf("%w: %w", categorised, timeErr), when},
		{"joined with a context error", errors.Join(context.Canceled, atoiErr), number},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.err == nil || !strings.Contains(tc.err.Error(), "SECRET") {
				t.Fatalf("fixture error %v does not carry the value that must not leak", tc.err)
			}
			rec := httptest.NewRecorder()
			httperr.Write(rec, tc.err)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("status = %d, want 400", rec.Code)
			}
			var got map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("body %q is not JSON: %v", rec.Body.String(), err)
			}
			if got["error"] != tc.want {
				t.Errorf("error body = %q, want %q", got["error"], tc.want)
			}
			if msg := httperr.Message(tc.err); msg != tc.want {
				t.Errorf("Message = %q, want %q", msg, tc.want)
			}
		})
	}
}

// The origin marker still wins: server-owned data is a 500, not a parse message.
func TestWrite_ServerDataParseFailureStaysInternal_5866(t *testing.T) {
	_, atoiErr := strconv.Atoi("SECRETVALUE")
	err := fmt.Errorf("row 7: %w", httperr.WrapServerData(atoiErr))
	if got := httperr.Status(err); got != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", got)
	}
	if got := httperr.Message(err); got != "internal server error" {
		t.Errorf("Message = %q, want %q", got, "internal server error")
	}
}
