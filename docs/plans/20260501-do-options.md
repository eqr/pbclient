# Extend AuthenticatedClient.Do with DoOption

## Overview

Let `AuthenticatedClient.Do` send arbitrary requests — custom Content-Type, additive
headers, and configurable stale-token statuses — while reusing the existing token,
retry, reauth, and 429 backoff logic.

Today `Do` hardcodes `Content-Type: application/json` whenever a body is present
(client.go:238) and treats only `{401, 403}` as signals to clear the token
(client.go:252). Callers cannot send non-JSON payloads, set custom headers, or
work around PocketBase's rule-check 404 quirk where an expired token surfaces as
`404 Not Found` instead of `401`.

This plan adds a variadic `...DoOption` parameter to `Do` (Option A from the
brainstorm). Existing callers stay source-compatible because variadic is
optional, but the `AuthenticatedClient` interface signature changes — any
external mock implementer must update. Module is tagged `v0.1.0` to signal the
interface break.

## Context (from discovery)

- Module path: `github.com/eqr/pbclient` (no `/vN` suffix → v0; bump to `v0.1.0`
  is a git tag, no path change required).
- Files relevant to the change:
  - `client.go` — `AuthenticatedClient` interface (lines 31–33), `Do` impl
    (lines 201–268), hardcoded `Content-Type` (line 238), stale-status check
    (line 252).
  - `client_test.go` — extend.
  - `README.md` — document new options.
- In-repo callers of `Do` (must continue compiling unchanged):
  - `kv.go` (5 sites)
  - `repository.go` (6 sites)
  - `migrations/runner.go` (2 sites)
  - `migrations/consumer_offsets.go` (3 sites)
  - `examples/consumer_example.go`, `examples/kv_example.go`,
    `examples/repository_example.go`
- Pattern in repo: existing functional options (`WithHTTPClient`, `WithLogger`,
  `WithTimeout`, `WithRetry`) follow the `func(*client)` shape — `DoOption` will
  mirror that shape with `func(*doConfig)`.

## Development Approach

- **testing approach**: Regular (code first, then tests within each task).
- complete each task fully before moving to the next.
- make small, focused changes.
- **CRITICAL: every task MUST include new/updated tests** for code changes in
  that task.
- **CRITICAL: all tests must pass before starting next task.**
- **CRITICAL: update this plan file when scope changes during implementation.**
- run tests after each change.
- preserve existing default behavior exactly: bodyless requests still send no
  Content-Type; bodied requests still default to `application/json`; default
  stale statuses remain `{401, 403}`.

## Testing Strategy

- **unit tests**: required for every task. Use the existing `httptest.Server`
  pattern from `client_test.go`. Test cases:
  - constructors: `WithContentType`, `WithHeader`, `WithAuthStaleStatuses`
    correctly mutate `doConfig`.
  - `Do` with no opts: behavior identical to today (default Content-Type for
    bodies, default stale statuses).
  - `WithContentType("text/plain")`: server sees `text/plain`.
  - `WithContentType("")` with body: no `Content-Type` header is sent.
  - `WithHeader("X-Foo", "a")` plus `WithHeader("X-Foo", "b")`: server sees both
    values (Header.Add semantics).
  - `WithAuthStaleStatuses(401, 403, 404)`: a 404 response triggers
    `clearToken` and a reauth on retry; 401/403 still do.
  - Default `Do` with 404: token is **not** cleared (regression guard).
- **e2e tests**: project has none — skip.

## Progress Tracking

- mark completed items with `[x]` immediately when done.
- add newly discovered tasks with ➕ prefix.
- document issues/blockers with ⚠️ prefix.
- update plan if implementation deviates from original scope.
- keep plan in sync with actual work done.

## Solution Overview

Add a private `doConfig` struct holding the per-request knobs, a public
`DoOption` functional-option type that mutates it, and three constructors. In
`Do`, build `doConfig` from defaults + applied opts at the top of the method,
then replace the hardcoded `Content-Type` set and the hardcoded `{401, 403}`
membership check with values from `cfg`. Auth/reauth, retry, 429 backoff, body
buffering, and ctx propagation are untouched.

The `AuthenticatedClient` interface gains `opts ...DoOption` on `Do`. This is
a breaking change for *implementers* of the interface (mocks), but
source-compatible for *callers* — no in-repo caller needs updating because
variadic params are optional.

## Technical Details

### Types (additions to `client.go`)

```go
// DoOption configures a single Do invocation.
type DoOption func(*doConfig)

// doConfig is the per-request configuration assembled from DoOptions.
type doConfig struct {
    contentType       string   // sentinel: "" means "do not set Content-Type"
    contentTypeSet    bool     // distinguish "default" from "explicitly empty"
    extraHeaders      http.Header
    authStaleStatuses []int
}

func defaultDoConfig(hasBody bool) doConfig {
    cfg := doConfig{
        extraHeaders:      http.Header{},
        authStaleStatuses: []int{http.StatusUnauthorized, http.StatusForbidden},
    }
    if hasBody {
        cfg.contentType = "application/json"
    }
    return cfg
}
```

Note: `contentTypeSet` lets `WithContentType("")` mean "do not send
Content-Type" (per brainstorm spec) without colliding with the bodyless default
of "no Content-Type". A bodied request with no `WithContentType` still gets
JSON; a bodied request with `WithContentType("")` gets no header at all.

### Constructors

```go
func WithContentType(ct string) DoOption {
    return func(c *doConfig) { c.contentType = ct; c.contentTypeSet = true }
}

func WithHeader(k, v string) DoOption {
    return func(c *doConfig) { c.extraHeaders.Add(k, v) }
}

func WithAuthStaleStatuses(codes ...int) DoOption {
    return func(c *doConfig) {
        c.authStaleStatuses = append(c.authStaleStatuses[:0:0], codes...)
    }
}
```

`WithAuthStaleStatuses` replaces (not extends) the default — passing
`(401, 403, 404)` explicitly opts into the PB rule-check 404 quirk; passing
`()` disables the stale-token detection entirely.

### Interface change

```go
type AuthenticatedClient interface {
    Do(ctx context.Context, method, path string, body io.Reader, opts ...DoOption) (*http.Response, error)
}
```

### `Do` impl changes

In `authenticatedClient.Do`:

1. After buffering `bodyBytes`, build `cfg := defaultDoConfig(bodyBytes != nil)`
   then apply each opt: `for _, o := range opts { if o != nil { o(&cfg) } }`.
2. Replace `if bodyBytes != nil { req.Header.Set("Content-Type", "application/json") }`
   with: set `Content-Type` to `cfg.contentType` iff `cfg.contentType != ""`.
   (Default still sends JSON for bodied requests; `WithContentType("")` skips.)
3. After setting Authorization, copy extra headers:
   `for k, vs := range cfg.extraHeaders { for _, v := range vs { req.Header.Add(k, v) } }`.
4. Replace `if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden`
   with membership check against `cfg.authStaleStatuses`.

### Versioning

- Module path stays `github.com/eqr/pbclient` (currently v0).
- Tag `v0.1.0` after merge — the breaking interface change warrants a minor
  bump within v0.

## What Goes Where

- **Implementation Steps** (`[ ]` checkboxes): all code, tests, and README
  changes within this repo.
- **Post-Completion** (no checkboxes): tagging `v0.1.0` in git, notifying any
  external consumers that implement the interface (mocks).

## Implementation Steps

### Task 1: Add `doConfig`, `DoOption`, and option constructors

**Files:**
- Modify: `/Users/eqr/code/pbclient/client.go`
- Modify: `/Users/eqr/code/pbclient/client_test.go`

- [ ] add `doConfig` struct, `DoOption` type, and `defaultDoConfig(hasBody bool)`
      to `client.go` (place above the existing `client` struct or near the
      other option types — match file convention).
- [ ] add `WithContentType`, `WithHeader`, `WithAuthStaleStatuses` constructors
      to `client.go`.
- [ ] write tests in `client_test.go` exercising each constructor against an
      empty `doConfig` (or against `defaultDoConfig(true)` / `defaultDoConfig(false)`):
      assert `contentType`, `contentTypeSet`, `extraHeaders` (incl. multi-value
      add), `authStaleStatuses` (incl. empty-args case).
- [ ] run tests: `go test ./...` — must pass before next task.

### Task 2: Wire `doConfig` into `Do` and update interface signature

**Files:**
- Modify: `/Users/eqr/code/pbclient/client.go`
- Modify: `/Users/eqr/code/pbclient/client_test.go`

- [ ] add `opts ...DoOption` to the `AuthenticatedClient.Do` interface method
      (client.go:32) and to the `authenticatedClient.Do` impl signature
      (client.go:201).
- [ ] inside `Do`, build `cfg := defaultDoConfig(bodyBytes != nil)` and apply
      each non-nil opt before the retry loop.
- [ ] replace the hardcoded `Content-Type: application/json` set
      (client.go:238) with: set header only when `cfg.contentType != ""`.
- [ ] after the Authorization header is set, copy `cfg.extraHeaders` onto
      `req.Header` using `Add` semantics (preserving multi-value entries).
- [ ] replace the `{401, 403}` literal check (client.go:252) with membership
      check against `cfg.authStaleStatuses`.
- [ ] write a test verifying default-behavior `Do` (no opts) still sends
      `application/json` for bodied requests and clears the token on 401/403
      (regression guard — this should largely pass with existing tests).
- [ ] write a test verifying default-behavior `Do` does **not** clear the
      token on a 404 response.
- [ ] run tests: `go test ./...` — must pass before next task.

### Task 3: Tests for each option's effect on `Do`

**Files:**
- Modify: `/Users/eqr/code/pbclient/client_test.go`

- [ ] add table-driven test for `WithContentType`: case `"text/plain"` → server
      sees `Content-Type: text/plain`; case `""` with body → no `Content-Type`
      header sent; case unspecified with body → `application/json` (default).
- [ ] add test for `WithHeader`: single call sets header; two calls with same
      key produce two values (verify via `r.Header.Values("X-Foo")` on the
      server side); two calls with different keys both arrive.
- [ ] add test for `WithAuthStaleStatuses(401, 403, 404)`: server returns 404
      first, then 200 on retry — assert reauth happened (token-mint endpoint
      hit twice) and final response is 200. Use the existing test-server
      pattern in `client_test.go`.
- [ ] add test for `WithAuthStaleStatuses()` (empty): a 401 response does
      **not** clear the token (opt-out path).
- [ ] run tests: `go test ./...` — must pass before next task.

### Task 4: Verify in-repo callers and full suite

**Files:**
- (no code changes expected)

- [ ] run `go build ./...` — confirms `kv.go`, `repository.go`,
      `migrations/runner.go`, `migrations/consumer_offsets.go`, and
      `examples/*.go` all still compile against the new variadic `Do`.
- [ ] run `go vet ./...`.
- [ ] run full test suite: `go test ./...`.
- [ ] (no new tests in this task — verification-only.)

### Task 5: README update and plan archival

**Files:**
- Modify: `/Users/eqr/code/pbclient/README.md`
- Move: this plan → `docs/plans/completed/20260501-do-options.md`

- [ ] document `WithContentType`, `WithHeader`, `WithAuthStaleStatuses` in
      `README.md` with a short usage example showing all three together.
- [ ] note the v0.1.0 interface change in README.
- [ ] mark all task checkboxes `[x]` in this plan file.
- [ ] move this plan to `docs/plans/completed/`.

## Post-Completion

*Items requiring manual intervention or external systems — no checkboxes,
informational only.*

**Release**:
- After merge, tag the module: `git tag v0.1.0 && git push origin v0.1.0`.
- This is a breaking interface change for anyone who *implements*
  `AuthenticatedClient` (e.g., test mocks). Existing in-repo callers are
  source-compatible because variadic params are optional.

**External system updates**:
- Notify any downstream consumers (if any exist outside this repo) that the
  `AuthenticatedClient.Do` interface gained a variadic parameter; mocks must
  update their signature.
