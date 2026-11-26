package viewhelpers_test

import (
	"bytes"
	"html/template"
	"testing"

	"github.com/inxpired/hexago-runtime/money"
	"github.com/inxpired/hexago-runtime/viewhelpers"
)

// TestDefaultFuncMap_RegistrationContract pins which helpers ship
// in the default map. Adding a helper is fine; removing or
// renaming one is a breaking change consumers depend on.
func TestDefaultFuncMap_RegistrationContract(t *testing.T) {
	want := []string{"hasPrefix", "hasSuffix", "formatIDR", "formatUSD", "formatMoney"}
	got := viewhelpers.DefaultFuncMap()
	for _, name := range want {
		if _, ok := got[name]; !ok {
			t.Errorf("DefaultFuncMap missing %q — registered set is the substrate-stable contract", name)
		}
	}
}

// TestDefaultFuncMap_FreshPerCall pins the no-shared-state property:
// each call returns a fresh map. Consumers must be able to mutate
// their copy (add custom helpers) without affecting other consumers.
func TestDefaultFuncMap_FreshPerCall(t *testing.T) {
	a := viewhelpers.DefaultFuncMap()
	b := viewhelpers.DefaultFuncMap()
	a["customForTestA"] = func() string { return "" }
	if _, leaked := b["customForTestA"]; leaked {
		t.Fatal("DefaultFuncMap returned a shared map — mutations to one consumer leak into others")
	}
}

// TestDefaultFuncMap_TemplateExecution pins end-to-end usage: each
// helper actually does what production html/template consumers
// expect when the FuncMap is wired into a real template.Parse.
func TestDefaultFuncMap_TemplateExecution(t *testing.T) {
	const tmpl = `{{ hasPrefix "abc" "ab" }}|{{ hasSuffix "abc" "bc" }}|{{ formatIDR 1350000 }}|{{ formatUSD 8500 }}|{{ formatMoney 8500 "USD" }}`
	tt, err := template.New("t").Funcs(viewhelpers.DefaultFuncMap()).Parse(tmpl)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	var buf bytes.Buffer
	if err := tt.Execute(&buf, nil); err != nil {
		t.Fatalf("execute: %v", err)
	}
	want := `true|true|1.350.000|$85.00|$85.00`
	if got := buf.String(); got != want {
		t.Errorf("template output = %q, want %q", got, want)
	}
}

// TestDefaultFuncMap_FormatMoneyAcceptsCurrencyType pins that the
// formatMoney template helper accepts a money.Currency-typed value
// from the data context, not just bare strings. Templates often
// pass the currency from a struct field (`{{ .Order.Currency }}`)
// where the field type is money.Currency; verify the binding works.
func TestDefaultFuncMap_FormatMoneyAcceptsCurrencyType(t *testing.T) {
	const tmpl = `{{ formatMoney .Amount .Currency }}`
	tt, err := template.New("t").Funcs(viewhelpers.DefaultFuncMap()).Parse(tmpl)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	data := struct {
		Amount   int64
		Currency money.Currency
	}{Amount: 1350000, Currency: money.IDR}
	var buf bytes.Buffer
	if err := tt.Execute(&buf, data); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if got := buf.String(); got != "Rp 1.350.000" {
		t.Errorf("template output = %q, want %q", got, "Rp 1.350.000")
	}
}

// TestTailwindMergeClass exercises the deterministic class-merge
// primitive across the conflict groups the view-IR renderer emits
// by default. The corpus is adapted from the public twmerge-go and
// dcastil/tailwind-merge test suites (both MIT-licensed, see NOTICE) — input
// and expected output preserved verbatim where the supported group
// set covers them; rephrased only where Hexago's narrower group
// list materially differs.
//
// Property the table protects: TailwindMergeClass(a, b, c) =
//
//	"resolved string where, for each property group, the LAST
//	 occurrence's value wins, occupying the FIRST occurrence's
//	 position; non-grouped tokens pass through in input order."
//
// New conflict groups land here first (red), then in viewhelpers.go.
func TestTailwindMergeClass(t *testing.T) {
	tests := []struct {
		name string
		in   []string
		want string
	}{
		// --- Trivial / smoke cases ----------------------------------------------
		{"empty input", []string{}, ""},
		{"single empty string", []string{""}, ""},
		{"whitespace only", []string{"   "}, ""},
		{"single class", []string{"p-4"}, "p-4"},
		{"multiple non-conflicting", []string{"p-4 text-center"}, "p-4 text-center"},
		{"trims extra whitespace", []string{"  p-4   text-center  "}, "p-4 text-center"},

		// --- Padding ------------------------------------------------------------
		{"padding shorthand conflict", []string{"p-4 p-6"}, "p-6"},
		{"padding shorthand across args", []string{"p-4", "p-6"}, "p-6"},
		{"padding-x conflict", []string{"px-4 px-2"}, "px-2"},
		{"padding-x and padding-y coexist", []string{"px-4 py-2"}, "px-4 py-2"},
		{"padding-t and padding-b coexist", []string{"pt-1 pb-2"}, "pt-1 pb-2"},
		{"px and pt coexist", []string{"px-4 pt-2"}, "px-4 pt-2"},
		{"shorthand p-4 clears earlier px-2", []string{"px-2 p-4"}, "p-4"},
		{"shorthand p-4 clears earlier pt-1 pb-2", []string{"pt-1 pb-2 p-4"}, "p-4"},
		{"px-2 after p-4 keeps p-4 and overrides x", []string{"p-4 px-2"}, "p-4 px-2"},

		// --- Margin -------------------------------------------------------------
		{"margin shorthand conflict", []string{"m-2 m-4"}, "m-4"},
		{"mx and my coexist", []string{"mx-2 my-4"}, "mx-2 my-4"},
		{"negative margin distinct from positive", []string{"mt-2 -mt-2"}, "mt-2 -mt-2"},
		{"negative margin overrides negative", []string{"-mt-2 -mt-4"}, "-mt-4"},
		{"m-4 clears mx-2", []string{"mx-2 m-4"}, "m-4"},

		// --- Gap ----------------------------------------------------------------
		{"gap conflict", []string{"gap-2 gap-4"}, "gap-4"},
		{"gap-x and gap-y coexist", []string{"gap-x-2 gap-y-4"}, "gap-x-2 gap-y-4"},
		{"gap shorthand clears gap-x", []string{"gap-x-2 gap-4"}, "gap-4"},

		// --- Space-between ------------------------------------------------------
		// space-y-* and space-x-* are sibling-margin utilities. They have no
		// shorthand (`space-4` isn't a Tailwind class), so axes coexist freely
		// and same-axis values conflict cleanly.
		{"space-y conflict", []string{"space-y-4 space-y-0"}, "space-y-0"},
		{"space-x conflict", []string{"space-x-2 space-x-6"}, "space-x-6"},
		{"space-x and space-y coexist", []string{"space-x-2 space-y-4"}, "space-x-2 space-y-4"},
		// First-occurrence position preserved: space-y group lands at position 0
		// (where space-y-4 first appeared), then the value is replaced by space-y-0.
		{"renderer default cleared by override", []string{"space-y-4", "flex items-end gap-2 space-y-0"}, "space-y-0 flex items-end gap-2"},

		// --- Display ------------------------------------------------------------
		{"display conflict block vs flex", []string{"block flex"}, "flex"},
		{"display conflict inline vs hidden", []string{"inline hidden"}, "hidden"},
		{"display conflict flex vs grid", []string{"flex grid"}, "grid"},
		{"display preserves non-conflict", []string{"flex p-4"}, "flex p-4"},

		// --- Position -----------------------------------------------------------
		{"position conflict", []string{"absolute relative"}, "relative"},
		{"position fixed wins", []string{"static fixed"}, "fixed"},

		// --- Background color ---------------------------------------------------
		{"bg color conflict", []string{"bg-blue-500 bg-emerald-600"}, "bg-emerald-600"},
		{"bg color override across args", []string{"bg-blue-500", "bg-emerald-600"}, "bg-emerald-600"},
		{"bg with hex arbitrary", []string{"bg-red-500 bg-[#fff]"}, "bg-[#fff]"},

		// --- Text size / color / align (disambiguation) -------------------------
		{"text size conflict", []string{"text-sm text-lg"}, "text-lg"},
		{"text color conflict", []string{"text-red-500 text-emerald-600"}, "text-emerald-600"},
		{"text size and color coexist", []string{"text-sm text-red-500"}, "text-sm text-red-500"},
		{"text size, color, align coexist", []string{"text-sm text-red-500 text-center"}, "text-sm text-red-500 text-center"},
		{"text align conflict", []string{"text-left text-center"}, "text-center"},

		// --- Font weight --------------------------------------------------------
		{"font weight conflict", []string{"font-thin font-bold"}, "font-bold"},
		{"font weight non conflict with text size", []string{"font-bold text-lg"}, "font-bold text-lg"},

		// --- Border width / color -----------------------------------------------
		{"border width keyword conflict", []string{"border border-2"}, "border-2"},
		{"border width side coexist with shorthand-later wins", []string{"border-t-2 border-4"}, "border-4"},
		{"border color conflict", []string{"border-red-500 border-blue-500"}, "border-blue-500"},
		{"border width and color coexist", []string{"border-2 border-red-500"}, "border-2 border-red-500"},
		{"border side widths coexist", []string{"border-t-2 border-b-4"}, "border-t-2 border-b-4"},

		// --- Rounded ------------------------------------------------------------
		{"rounded conflict", []string{"rounded-sm rounded-lg"}, "rounded-lg"},
		{"rounded side conflict", []string{"rounded-l-md rounded-l-xl"}, "rounded-l-xl"},
		{"rounded different sides coexist", []string{"rounded-l-md rounded-r-xl"}, "rounded-l-md rounded-r-xl"},
		{"rounded shorthand clears sides", []string{"rounded-l-md rounded-r-xl rounded-lg"}, "rounded-lg"},
		{"rounded corner coexists with side", []string{"rounded-tl-md rounded-tr-md"}, "rounded-tl-md rounded-tr-md"},

		// --- Shadow -------------------------------------------------------------
		{"shadow conflict", []string{"shadow-sm shadow-md"}, "shadow-md"},
		{"shadow-none replaces shadow", []string{"shadow shadow-none"}, "shadow-none"},

		// --- Width / height -----------------------------------------------------
		{"width conflict", []string{"w-4 w-1/2"}, "w-1/2"},
		{"height conflict", []string{"h-4 h-full"}, "h-full"},
		{"min-w and max-w coexist", []string{"min-w-0 max-w-md"}, "min-w-0 max-w-md"},
		{"min-h conflict", []string{"min-h-0 min-h-screen"}, "min-h-screen"},
		{"max-h conflict", []string{"max-h-32 max-h-64"}, "max-h-64"},
		{"w and h coexist", []string{"w-4 h-4"}, "w-4 h-4"},

		// --- Flex / alignment / justify ----------------------------------------
		{"flex direction conflict", []string{"flex-row flex-col"}, "flex-col"},
		{"items conflict", []string{"items-start items-center"}, "items-center"},
		{"justify conflict", []string{"justify-start justify-between"}, "justify-between"},
		{"flex direction independent of display flex", []string{"flex flex-col"}, "flex flex-col"},

		// --- Variant-aware -----------------------------------------------------
		{"hover variant independent of base", []string{"p-4 hover:p-6"}, "p-4 hover:p-6"},
		{"hover variant own conflict", []string{"hover:p-4 hover:p-6"}, "hover:p-6"},
		{"md variant independent of base", []string{"p-4 md:p-6"}, "p-4 md:p-6"},
		{"md and lg variants coexist", []string{"md:p-4 lg:p-6"}, "md:p-4 lg:p-6"},
		{"md variant own conflict", []string{"md:bg-red-500 md:bg-blue-500"}, "md:bg-blue-500"},
		{"hover md stacked variant", []string{"hover:md:p-4 hover:md:p-6"}, "hover:md:p-6"},
		{"dark variant independent", []string{"text-black dark:text-white"}, "text-black dark:text-white"},
		{"focus variant own conflict", []string{"focus:bg-red-500 focus:bg-blue-500"}, "focus:bg-blue-500"},

		// --- Important prefix --------------------------------------------------
		{"important independent of normal", []string{"p-4 !p-6"}, "p-4 !p-6"},
		{"important own conflict", []string{"!p-4 !p-6"}, "!p-6"},

		// --- Arbitrary value pass-through --------------------------------------
		{"arbitrary padding value", []string{"p-[7px]"}, "p-[7px]"},
		{"arbitrary padding overrides regular", []string{"p-4 p-[7px]"}, "p-[7px]"},
		{"arbitrary bg overrides regular", []string{"bg-red-500 bg-[#abc]"}, "bg-[#abc]"},

		// --- Unknown utilities pass through ------------------------------------
		{"unknown utility pass through", []string{"my-custom-class p-4"}, "my-custom-class p-4"},
		{"two unknown utilities preserve order", []string{"foo bar"}, "foo bar"},
		{"unknown plus conflict", []string{"foo p-4 p-6 bar"}, "foo p-6 bar"},

		// --- Position-preservation ---------------------------------------------
		{"first-occurrence position preserved on override", []string{"p-4 bg-blue-500 p-6 bg-emerald-600"}, "p-6 bg-emerald-600"},
		{"position with intermixed unknown", []string{"foo p-4 baz p-6 bar"}, "foo p-6 baz bar"},

		// --- Three-layer composition (the renderer use-case) -------------------
		{"three-layer override", []string{"p-4 bg-blue-500 text-sm", "p-6", "bg-emerald-600"}, "p-6 bg-emerald-600 text-sm"},
		{"three-layer with empty middle", []string{"p-4 bg-blue-500", "", "p-6"}, "p-6 bg-blue-500"},
		{"layer-2 only", []string{"p-4 bg-blue-500", "", ""}, "p-4 bg-blue-500"},
		{"variant in consumer layer wins variant group", []string{"hover:bg-red-500", "hover:bg-emerald-600"}, "hover:bg-emerald-600"},

		// --- Regression: Bug #589 — bare `gap` mapped to gap-x group -----------
		// Bare `gap` is the shorthand (same group as gap-4, gap-8 etc.) and must
		// conflict with other gap-all tokens; later wins.
		{"gap bare shorthand conflicts with gap-N", []string{"gap-4 gap"}, "gap"},
		{"gap-N conflicts with bare gap shorthand", []string{"gap gap-4"}, "gap-4"},
		{"gap shorthand clears earlier gap-x", []string{"gap-x-2 gap-4"}, "gap-4"},
		{"gap-N coexists with later gap-x longhand", []string{"gap-4 gap-x-2"}, "gap-4 gap-x-2"},
		{"bare gap coexists with later gap-x longhand", []string{"gap gap-x-2"}, "gap gap-x-2"},

		// --- Regression: Bug #594 — text-[...] arbitrary-size in text-color group
		// Arbitrary-value text-size tokens like text-[14px] must be in the
		// text-size conflict group, NOT text-color.
		{"arbitrary text-size conflicts with named text-size", []string{"text-sm text-[14px]"}, "text-[14px]"},
		{"named text-size conflicts with arbitrary text-size", []string{"text-[14px] text-sm"}, "text-sm"},
		{"arbitrary text-size and text-color coexist", []string{"text-red-500 text-[14px]"}, "text-red-500 text-[14px]"},
		{"text-color and arbitrary text-size coexist", []string{"text-[14px] text-red-500"}, "text-[14px] text-red-500"},
		{"arbitrary text-sizes conflict with each other", []string{"text-[14px] text-[1rem]"}, "text-[1rem]"},

		// --- #4975 item 6: arbitrary text COLOURS are text-color, not text-size.
		{"arbitrary hex colour conflicts with named colour", []string{"text-white text-[#123456]"}, "text-[#123456]"},
		{"named colour conflicts with arbitrary hex colour", []string{"text-[#123456] text-white"}, "text-white"},
		{"arbitrary rgb colour conflicts with named colour", []string{"text-white text-[rgb(18,52,86)]"}, "text-[rgb(18,52,86)]"},
		{"arbitrary hsla colour conflicts with named colour", []string{"text-white text-[hsla(210,50%,20%,0.9)]"}, "text-[hsla(210,50%,20%,0.9)]"},
		{"arbitrary oklch colour conflicts with named colour", []string{"text-white text-[oklch(0.5_0.1_200)]"}, "text-[oklch(0.5_0.1_200)]"},
		{"arbitrary color: hint conflicts with named colour", []string{"text-white text-[color:var(--ink)]"}, "text-[color:var(--ink)]"},
		{"arbitrary colour keeps text-size", []string{"text-[#123456] text-[14px]"}, "text-[#123456] text-[14px]"},
		{"bare var() stays text-size", []string{"text-white text-[var(--x)]"}, "text-white text-[var(--x)]"},
		{"variant arbitrary colour conflicts in its own variant", []string{"hover:text-white hover:text-[#123456]"}, "hover:text-[#123456]"},
		// #4975 review: every CSS colour function Tailwind passes through as a colour.
		{"arbitrary hwb colour conflicts with named colour", []string{"text-white text-[hwb(210_20%_30%)]"}, "text-[hwb(210_20%_30%)]"},
		{"arbitrary lab colour conflicts with named colour", []string{"text-white text-[lab(50%_20_-30)]"}, "text-[lab(50%_20_-30)]"},
		{"arbitrary lch colour conflicts with named colour", []string{"text-white text-[lch(50%_40_200)]"}, "text-[lch(50%_40_200)]"},
		{"arbitrary oklab colour conflicts with named colour", []string{"text-white text-[oklab(0.5_0.1_0.1)]"}, "text-[oklab(0.5_0.1_0.1)]"},
		{"arbitrary color() colour conflicts with named colour", []string{"text-white text-[color(display-p3_0.2_0.4_0.6)]"}, "text-[color(display-p3_0.2_0.4_0.6)]"},
		{"arbitrary color-mix() colour conflicts with named colour", []string{"text-white text-[color-mix(in_srgb,red,blue)]"}, "text-[color-mix(in_srgb,red,blue)]"},
		{"bare keyword stays text-size", []string{"text-white text-[red]"}, "text-white text-[red]"},
		// lastVariantColon: a bracketed colon after a real variant, a variant
		// stack, an important prefix, and a bracketed arbitrary variant.
		{"variant + color: hint conflicts in its own variant", []string{"hover:text-white hover:text-[color:var(--x)]"}, "hover:text-[color:var(--x)]"},
		{"variant stack + color: hint conflicts in its own stack", []string{"dark:hover:text-white dark:hover:text-[color:#fff]"}, "dark:hover:text-[color:#fff]"},
		{"variant + color: hint leaves the base variant alone", []string{"text-white hover:text-[color:#fff]"}, "text-white hover:text-[color:#fff]"},
		{"important color: hint conflicts with important colour", []string{"!text-white !text-[color:#fff]"}, "!text-[color:#fff]"},
		{"bracketed arbitrary variant keeps its own group", []string{"[&:hover]:text-white [&:hover]:text-red-500"}, "[&:hover]:text-red-500"},
		// bg-[url(..)] is a background IMAGE: it coexists with a bg colour
		// (absolute URLs used to pass through only because the old splitter
		// cut at the `:` of https://).
		{"absolute url() background coexists with bg colour", []string{"bg-white bg-[url(https://x.test/a.png)]"}, "bg-white bg-[url(https://x.test/a.png)]"},
		{"relative url() background coexists with bg colour", []string{"bg-[url(/a.png)] bg-white"}, "bg-[url(/a.png)] bg-white"},
		{"url() backgrounds conflict with each other", []string{"bg-[url(/a.png)] bg-[url(https://x.test/b.png)]"}, "bg-[url(https://x.test/b.png)]"},

		// --- Regression: Bug #593 — bg-layout utilities grouped with bg-color ---
		// bg-cover, bg-contain, bg-center etc. target separate CSS properties
		// (background-size, background-position, …) and must NOT conflict with
		// bg-color tokens.
		{"bg-cover and bg-color coexist", []string{"bg-red-500 bg-cover"}, "bg-red-500 bg-cover"},
		{"bg-contain and bg-color coexist", []string{"bg-red-500 bg-contain"}, "bg-red-500 bg-contain"},
		{"bg-center and bg-color coexist", []string{"bg-red-500 bg-center"}, "bg-red-500 bg-center"},
		{"bg-no-repeat and bg-color coexist", []string{"bg-red-500 bg-no-repeat"}, "bg-red-500 bg-no-repeat"},
		{"bg-repeat and bg-color coexist", []string{"bg-red-500 bg-repeat"}, "bg-red-500 bg-repeat"},
		{"bg-fixed and bg-color coexist", []string{"bg-red-500 bg-fixed"}, "bg-red-500 bg-fixed"},
		{"bg-opacity-50 and bg-color coexist", []string{"bg-red-500 bg-opacity-50"}, "bg-red-500 bg-opacity-50"},
		{"bg-opacity conflict", []string{"bg-opacity-50 bg-opacity-75"}, "bg-opacity-75"},
		{"three-layer bg: color + size + repeat coexist", []string{"bg-red-500", "bg-cover", "bg-no-repeat"}, "bg-red-500 bg-cover bg-no-repeat"},
		{"bg-color still conflicts with another bg-color", []string{"bg-red-500 bg-blue-500"}, "bg-blue-500"},

		// --- Regression: Bug #3351 — text-opacity grouped with text-color ---
		// text-opacity-* targets a separate CSS property (the color's alpha),
		// mirroring bg-opacity. It must NOT conflict with text-<color>; the
		// opacity modifies the color rather than replacing it.
		{"text-opacity-50 and text-color coexist", []string{"text-red-500 text-opacity-50"}, "text-red-500 text-opacity-50"},
		{"text-color and text-opacity-50 coexist", []string{"text-opacity-50 text-red-500"}, "text-opacity-50 text-red-500"},
		{"text-opacity conflict", []string{"text-opacity-50 text-opacity-75"}, "text-opacity-75"},
		{"text-color still conflicts with another text-color", []string{"text-red-500 text-blue-500"}, "text-blue-500"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := viewhelpers.TailwindMergeClass(tc.in...)
			if got != tc.want {
				t.Errorf("TailwindMergeClass(%v)\n  got:  %q\n  want: %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestTailwindMergeClass_NoMutationOfInputs pins that callers can
// safely pass the same slice multiple times without observing
// modifications. The merge primitive is read-only over inputs.
func TestTailwindMergeClass_NoMutationOfInputs(t *testing.T) {
	in := []string{"p-4 bg-blue-500", "p-6"}
	original := []string{in[0], in[1]}
	_ = viewhelpers.TailwindMergeClass(in...)
	if in[0] != original[0] || in[1] != original[1] {
		t.Errorf("TailwindMergeClass mutated inputs: before=%v after=%v", original, in)
	}
}

// TestTailwindMergeClass_Idempotent pins that running the merge
// twice on its own output produces the same result — useful when
// callers compose merge calls and need stability.
func TestTailwindMergeClass_Idempotent(t *testing.T) {
	once := viewhelpers.TailwindMergeClass("p-4 bg-blue-500", "p-6", "bg-emerald-600")
	twice := viewhelpers.TailwindMergeClass(once)
	if once != twice {
		t.Errorf("TailwindMergeClass not idempotent: once=%q twice=%q", once, twice)
	}
}
