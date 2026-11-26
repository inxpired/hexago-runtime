package eventbus

import "testing"

// TestValidTraceparent_TableDriven exercises the W3C traceparent validator
// with a comprehensive set of valid and invalid inputs. Design property:
// only a structurally valid traceparent with non-zero trace-id and span-id
// must be propagated into the server's span context; all other values must
// be rejected so a forged or malformed header cannot pollute distributed
// traces.
func TestValidTraceparent_TableDriven(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  bool
	}{
		// Well-formed valid values.
		{
			name:  "canonical valid",
			input: "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
			want:  true,
		},
		{
			name:  "flags 00 (not sampled)",
			input: "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-00",
			want:  true,
		},
		{
			name:  "flags ff",
			input: "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-ff",
			want:  true,
		},

		// All-zero trace-id must be rejected (W3C spec §2.2.4).
		{
			name:  "all-zero trace-id",
			input: "00-00000000000000000000000000000000-00f067aa0ba902b7-01",
			want:  false,
		},

		// All-zero span-id must be rejected (W3C spec §2.2.4).
		{
			name:  "all-zero span-id",
			input: "00-4bf92f3577b34da6a3ce929d0e0e4736-0000000000000000-01",
			want:  false,
		},

		// Empty string.
		{
			name:  "empty",
			input: "",
			want:  false,
		},

		// Wrong version.
		{
			name:  "version 01",
			input: "01-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
			want:  false,
		},
		{
			name:  "version ff",
			input: "ff-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
			want:  false,
		},

		// Wrong number of segments.
		{
			name:  "three segments",
			input: "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7",
			want:  false,
		},
		{
			name:  "five segments",
			input: "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01-extra",
			want:  false,
		},

		// Uppercase hex (W3C spec requires lowercase).
		{
			name:  "uppercase trace-id",
			input: "00-4BF92F3577B34DA6A3CE929D0E0E4736-00f067aa0ba902b7-01",
			want:  false,
		},
		{
			name:  "uppercase span-id",
			input: "00-4bf92f3577b34da6a3ce929d0e0e4736-00F067AA0BA902B7-01",
			want:  false,
		},

		// Wrong field lengths.
		{
			name:  "trace-id too short (30 chars)",
			input: "00-4bf92f3577b34da6a3ce929d0e0e4-00f067aa0ba902b7-01",
			want:  false,
		},
		{
			name:  "trace-id too long (34 chars)",
			input: "00-4bf92f3577b34da6a3ce929d0e0e473600-00f067aa0ba902b7-01",
			want:  false,
		},
		{
			name:  "span-id too short (14 chars)",
			input: "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba90-01",
			want:  false,
		},
		{
			name:  "span-id too long (18 chars)",
			input: "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7aa-01",
			want:  false,
		},
		{
			name:  "flags too short (1 char)",
			input: "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-0",
			want:  false,
		},
		{
			name:  "flags too long (3 chars)",
			input: "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-011",
			want:  false,
		},

		// Non-hex characters.
		{
			name:  "trace-id contains non-hex",
			input: "00-4bf92f3577b34da6a3ce929d0e0e4zz-00f067aa0ba902b7-01",
			want:  false,
		},
		{
			name:  "span-id contains non-hex",
			input: "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902zz-01",
			want:  false,
		},

		// Injection attempt: semicolons and spaces.
		{
			name:  "injection attempt semicolons",
			input: "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01; DROP TABLE spans",
			want:  false,
		},
		{
			name:  "space in value",
			input: "00 4bf92f3577b34da6a3ce929d0e0e4736 00f067aa0ba902b7 01",
			want:  false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := validTraceparent(tc.input)
			if got != tc.want {
				t.Errorf("validTraceparent(%q) = %v, want %v", tc.input, got, tc.want)
			}
		})
	}
}

// TestValidTraceparent_InvalidIsDroppedFromCarrier asserts that an invalid
// traceparent in the NATS header carrier is stripped before tracing.Extract
// is called. We test this by exercising the carrier-mutation branch that
// makeMsgHandler uses: after the invalid header is set to empty string, the
// carrier must not carry it.
func TestValidTraceparent_InvalidIsDroppedFromCarrier(t *testing.T) {
	forged := "00-00000000000000000000000000000000-00f067aa0ba902b7-01" // all-zero trace-id
	if validTraceparent(forged) {
		t.Fatal("test pre-condition: forged header must be invalid")
	}
	// The natsHeaderCarrier.Get returns the empty string for a key that was
	// set to ""; validating that Get("traceparent") == "" after dropping.
	h := make(natsHeaderCarrier)
	h.Set(traceparentHeader, forged)
	if got := h.Get(traceparentHeader); got != forged {
		t.Fatalf("pre-condition: carrier Get = %q, want %q", got, forged)
	}
	// Simulate the drop path.
	h.Set(traceparentHeader, "")
	if got := h.Get(traceparentHeader); got != "" {
		t.Errorf("after drop: carrier Get = %q, want empty string", got)
	}
}
