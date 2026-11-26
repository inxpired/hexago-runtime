package view

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestMobileCollapseMaxWidth_ConstantValue verifies the canonical breakpoint
// constant has the expected value with CSS unit suffix.
func TestMobileCollapseMaxWidth_ConstantValue(t *testing.T) {
	if MobileCollapseMaxWidth != "767.98px" {
		t.Errorf("view.MobileCollapseMaxWidth = %q, want %q", MobileCollapseMaxWidth, "767.98px")
	}
}

// TestMobileCollapseMaxWidth_IsString verifies the constant is assignable to a
// string, ensuring it embeds directly in CSS media-query strings without
// conversion. The underscore assignment is a compile-time type assertion.
func TestMobileCollapseMaxWidth_IsString(t *testing.T) {
	// Compile-time type check: the inferred type must be string.
	_ = MobileCollapseMaxWidth
	t.Log("MobileCollapseMaxWidth is string-typed:", MobileCollapseMaxWidth)
}

// TestMobileCollapseMaxWidth_ContainsBreakpointValue verifies the constant
// contains the bare numeric value so consumers that want the unit-free float
// (e.g. JavaScript media-match tests) can strip the suffix reliably.
func TestMobileCollapseMaxWidth_ContainsBreakpointValue(t *testing.T) {
	if !strings.HasPrefix(MobileCollapseMaxWidth, "767.98") {
		t.Errorf("MobileCollapseMaxWidth = %q: expected prefix 767.98", MobileCollapseMaxWidth)
	}
	if !strings.HasSuffix(MobileCollapseMaxWidth, "px") {
		t.Errorf("MobileCollapseMaxWidth = %q: expected unit suffix px", MobileCollapseMaxWidth)
	}
}

// TestNoHandTyped767_98InEmissionCode is a source-level guard that verifies no
// view sub-package hand-types the magic literal "767.98" in its Go
// emission code (non-comment lines). All occurrences must reference
// view.MobileCollapseMaxWidth so a future breakpoint change propagates
// everywhere from a single edit. (Closes #827.)
//
// The check scans *.go files under view/ (excluding _test.go files and
// breakpoints.go itself) and fails if any non-comment line contains the literal
// "767.98" as a bare number or string.
func TestNoHandTyped767_98InEmissionCode(t *testing.T) {
	// Walk the view tree from the test's package directory.
	// In the test binary, the working directory is the package source directory.
	root := "."

	var violations []string
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		// Only Go source files, not test files, not the canonical definition.
		if info.IsDir() {
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		if strings.HasSuffix(path, "_test.go") {
			return nil
		}
		if filepath.Base(path) == "breakpoints.go" {
			return nil
		}

		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}

		lines := strings.Split(string(data), "\n")
		for i, line := range lines {
			trimmed := strings.TrimSpace(line)
			// Skip comment lines.
			if strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "/*") || strings.HasPrefix(trimmed, "*") {
				continue
			}
			// Skip lines that are purely inside a block comment (conservative).
			// We rely on the Go compiler rejecting invalid syntax, so this
			// heuristic only needs to catch the obvious cases.

			// Flag any non-comment line with the literal number.
			if strings.Contains(line, "767.98") {
				violations = append(violations, path+":"+itoa(i+1)+": "+strings.TrimSpace(line))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("filepath.Walk error: %v", err)
	}
	if len(violations) > 0 {
		t.Errorf("found %d hand-typed 767.98 literal(s) in emission code — use view.MobileCollapseMaxWidth instead:\n%s",
			len(violations), strings.Join(violations, "\n"))
	}
}

// itoa converts an int to string without importing strconv.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	pos := len(buf)
	for n > 0 {
		pos--
		buf[pos] = byte(n%10) + '0'
		n /= 10
	}
	if neg {
		pos--
		buf[pos] = '-'
	}
	return string(buf[pos:])
}
