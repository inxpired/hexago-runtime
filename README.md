# hexago-runtime

The runtime library of **Hexago**, a code generator for hexagonal-architecture Go services. Hexago scaffolds entities, ports, services, adapters and the wiring between services; the code it generates imports this module for the parts every service shares: transport helpers, error categories, health checks, tracing, an event bus with a transactional outbox, and a server-rendered view layer.

The generator itself is not part of this repository. The packages here are ordinary Go packages built on the standard library's `net/http` and `log/slog`, and you can use them without it.

## Install

```sh
go get github.com/inxpired/hexago-runtime@v0.2.0
```

Requires Go 1.26 or later. The module is at version 0: an API may change between minor releases.

## Quickstart

A service with a readiness endpoint, request middleware, error mapping and graceful shutdown:

```go
package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"github.com/inxpired/hexago-runtime/errcat"
	"github.com/inxpired/hexago-runtime/healthz"
	"github.com/inxpired/hexago-runtime/httperr"
	"github.com/inxpired/hexago-runtime/middleware"
	"github.com/inxpired/hexago-runtime/server"
)

// A sentinel carries its category; each transport maps it to its own status.
var errBookNotFound = errcat.New("book: not found", errcat.NotFound)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	ready := healthz.NewRegistry()
	ready.Register(healthz.CheckFunc("self", func(context.Context) error { return nil }))

	mux := http.NewServeMux()
	mux.Handle("GET /readyz", ready.Handler())
	mux.HandleFunc("GET /books/{id}", func(w http.ResponseWriter, _ *http.Request) {
		httperr.Write(w, errBookNotFound) // responds 404 with a JSON error body
	})

	srv := server.New(":8080", middleware.Default(logger)(mux))
	if err := server.RunHTTP(ctx, srv, logger, "rest"); err != nil {
		logger.Error("server stopped", "error", err)
		os.Exit(1)
	}
}
```

## Package map

All import paths start with `github.com/inxpired/hexago-runtime/`.

### Transport

| Package | What it does |
|---|---|
| `server` | `http.Server` builder and context-bound lifecycle with graceful shutdown |
| `grpcserver` | The same lifecycle for a gRPC server |
| `middleware` | Request ids, logging, recovery, deadlines, locale and tracing middleware |
| `httperr` | Error-to-HTTP-status mapping and JSON error bodies |
| `grpcerr` | Error-to-gRPC-status mapping |
| `errcat` | Transport-neutral error categories that domain sentinels carry |
| `httputil` | URL composition helpers |
| `htmx` | Request and response primitives for htmx handlers, CSRF included |
| `streaming` | Server-side streaming of a page shell before slow content |
| `earlyhints` | `103 Early Hints` middleware |
| `healthz` | Dependency-aware readiness registry and built-in checks |
| `tracing` | OpenTelemetry setup and W3C trace-context propagation |

### Security

| Package | What it does |
|---|---|
| `auth` | Argon2id password hashing and HS256 JWT helpers |
| `authn` | Carries the authenticated user identity through a request context |
| `intersvcauth` | Service-to-service authentication over HTTP and gRPC |
| `encryptor` | Field encryption with blind indexes |
| `writeguard` | An application write guard consulted inside a write transaction |
| `uploads` | Image upload handler with content-addressed storage |

#### Inter-service tokens over insecure connections

`intersvcauth.PerRPCCredentials` does not require transport security: gRPC attaches its bearer token to calls over a plaintext connection too, and `intersvcauth.Transport` likewise sends the token to an `http://` URL. Anyone who can read that traffic can replay the token against the same callee until it expires, with the tenant and owner claims it carries. The default stays permissive for local development. Over a network you do not fully trust, use TLS, and for gRPC use `intersvcauth.SecurePerRPCCredentials`, which makes gRPC refuse a connection without transport security:

```go
creds := intersvcauth.SecurePerRPCCredentials(signer, "orders",
	func(string) string { return "billing" })
conn, err := grpc.NewClient(target,
	grpc.WithTransportCredentials(credentials.NewTLS(tlsConfig)),
	grpc.WithPerRPCCredentials(creds),
)
```

#### Errors the transports send

`httperr` and `grpcerr` read the category an `errcat` sentinel carries. The credential and token sentinels of `auth` are `Unauthorized` (401), `auth.ErrPasswordTooLong` is `BadRequest` (400), and `auth.ErrInsecureSecret` and `auth.ErrInvalidTTL` stay internal (500). `httperr` answers a `strconv`, time-parse or JSON unknown-field error with 400 and a fixed message that carries no wrap prefix, value or field name.

### Data and messaging

| Package | What it does |
|---|---|
| `txmanager` | The transaction boundary a service owns |
| `eventbus` | Domain events in process or over NATS JetStream |
| `outbox` | Transactional outbox for reliable event delivery |
| `outbox/outboxtest` | Behavioral contract tests for an outbox store |
| `idempotency` | Deduplication by idempotency key |
| `idempotency/redisstore` | Redis store for `idempotency` |
| `resilience` | Per-target circuit breaker and bounded retry |
| `sqlerr` | Classifies SQL driver errors into error categories |
| `sqlimport` | Declarative one-off imports from legacy SQL databases |
| `storage` | Sentinel errors for object storage adapters |
| `ulid` | ULID generation |

### Content and formatting

| Package | What it does |
|---|---|
| `i18n` | Locale propagation through context |
| `money` | Formats amounts held in minor units |
| `slugify` | URL slugs |
| `richtext` | Markdown to safe HTML |
| `listfilter` | Substring filtering for in-memory lists |
| `images` | Resizing and format-negotiated image pipeline |
| `seo` | JSON-LD, social meta tags, sitemap and robots handlers |
| `serveassets` | Asset minification, cache headers and vendored htmx and Alpine.js |
| `sw` | Service worker generation |

### Views

Handlers build a typed view tree and a renderer turns it into HTML. Default styling uses Tailwind CSS class names.

| Package | What it does |
|---|---|
| `view` | The view tree types |
| `view/htmltmpl` | The `html/template` renderer |
| `view/conformancetest` | Conformance tests for a renderer |
| `view/urlsafe` | URL scheme sanitizer used by the builders |
| `viewhelpers` | A default `html/template` function map |
| `viewrender` | Value-to-display helpers |
| `view/autotable` | A table from any slice of structs |
| `view/filterbar` | Filter bar |
| `view/pagination` | Pagination strip |
| `view/emptystate` | Empty state row |
| `view/loadingstate` | Loading skeleton |
| `view/detailpage` | Content detail page composition |
| `view/alternatingrows` | Alternating image and text rows |
| `view/balancedcardgrid` | Card grid without orphans |
| `view/bentogrid` | Variable-span tile grid |
| `view/contact` | Contact form that opens a messaging app |
| `view/ctastrip` | Call-to-action band |
| `view/editorialtoc` | Numbered table of contents |
| `view/iconcard` | Icon card |
| `view/imagefade` | Image that fades into the page |
| `view/magazinesplitrow` | Half media, half prose row |
| `view/numberedrowlist` | Numbered row list |
| `view/rotator` | Auto-advancing slide stack |
| `view/sectionhead` | Section head and foot |
| `view/sectionhero` | Hero section |
| `view/stickyscroll` | Sticky navigation with scroll spy |
| `view/testimonialspotlight` | Single pull quote |

## Styling the views

The renderer and the view builders emit Tailwind CSS class names; the module ships no stylesheet. The setup below is for Tailwind CSS v3.

1. The default classes use a `primary` colour besides Tailwind's built-in palettes. Define it as CSS custom properties (RGB triplets), one per shade:

   ```css
   :root {
     --color-primary-50: 236 253 245;
     --color-primary-300: 110 231 183;
     --color-primary-400: 52 211 153;
     --color-primary-500: 16 185 129;
     --color-primary-600: 5 150 105;
     --color-primary-700: 4 120 87;
     --color-primary-800: 6 95 70;
     --color-primary-900: 6 78 59;
   }
   ```

2. In `tailwind.config.js`, map `primary` to those properties and add this module's view directories to the content globs, or their classes are purged. With `go mod vendor` the module is under `vendor/github.com/inxpired/hexago-runtime`; without it, `go list -m -f '{{.Dir}}' github.com/inxpired/hexago-runtime` prints its directory in the module cache, which changes with each version.

   ```js
   const runtime = './vendor/github.com/inxpired/hexago-runtime'
   const shade = (n) => `rgb(var(--color-primary-${n}) / <alpha-value>)`

   module.exports = {
     content: [
       './**/*.{go,html}',
       `${runtime}/view/**/*.go`,
       `${runtime}/viewhelpers/*.go`,
       `${runtime}/viewrender/*.go`,
     ],
     darkMode: 'class',
     theme: {
       extend: {
         colors: {
           primary: Object.fromEntries([50, 300, 400, 500, 600, 700, 800, 900].map((n) => [n, shade(n)])),
         },
       },
     },
   }
   ```

3. Alerts carry no colour of their own. Style `.alert-info`, `.alert-success`, `.alert-warn` and `.alert-error` in your CSS. The renderer builds these names at run time, so the content scan never sees them: define the rules outside `@layer`, or add the four names to the config's `safelist`, or they are purged. The other semantic class names in the output (for example `empty-state-title`) are hooks you may style too.

## Releases

This repository is published from Hexago's source tree, one snapshot commit per release. Changes are made upstream, so a pull request here cannot be merged as it is; open an issue instead.

Comments in the code refer to issue and pull request numbers (`#1234`) of the private Hexago repository. They are kept as history and do not point at issues here.

## Security

See [SECURITY.md](SECURITY.md).

## License

Apache License 2.0, see [LICENSE](LICENSE). Third-party code and dependencies are listed in [NOTICE](NOTICE).
