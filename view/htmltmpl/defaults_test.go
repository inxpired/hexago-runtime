package htmltmpl

// Re-export of the Tier-2 default class strings for the external
// `htmltmpl_test` package. Tests assert byte-stable HTML output that
// embeds these defaults; exporting them keeps the test goldens
// declarative (assert the design intent, not a copy-pasted literal).
//
// File suffix `_test.go` ensures the symbols are linked only for
// testing — production builds never see them.
var (
	// Button per-kind defaults. The submit default is the one a caller
	// that keeps the default label renders: the outline plus both modes'
	// state inks (buttonSubmitDefault).
	DefaultButtonSubmitClass = buttonSubmitDefault("")
	DefaultButtonActionClass = defaultButtonActionClass
	DefaultButtonLinkClass   = defaultButtonLinkClass

	// Link, Form, Table.
	DefaultLinkClass  = defaultLinkClass
	DefaultFormClass  = defaultFormClass
	DefaultTableClass = defaultTableClass

	// Field surface — input, visible label span, error list, select, helper text.
	DefaultFieldInputClass      = defaultFieldInputClass
	DefaultFieldSelectClass     = defaultFieldSelectClass
	DefaultFieldLabelClass      = defaultFieldLabelClass
	DefaultFieldErrorListClass  = defaultFieldErrorListClass
	DefaultFieldHelperTextClass = defaultFieldHelperTextClass

	// Icon.
	//
	// The Pagination / EmptyState / FilterBar / LoadingState default-class
	// re-exports were removed in the IR-tier tidy-up (Phase 2): those four
	// components became Tier-2 builders and their default-class strings now
	// live in the builder packages (view/pagination, .../emptystate,
	// .../filterbar, .../loadingstate), each with its own golden tests.
	DefaultIconClass = defaultIconClass

	// Alert per-level.
	DefaultAlertInfoClass    = defaultAlertInfoClass
	DefaultAlertSuccessClass = defaultAlertSuccessClass
	DefaultAlertWarnClass    = defaultAlertWarnClass
	DefaultAlertErrorClass   = defaultAlertErrorClass

	// Modal.
	DefaultModalClass = defaultModalClass
)
