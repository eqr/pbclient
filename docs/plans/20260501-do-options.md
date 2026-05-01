# Extend AuthenticatedClient.Do with DoOption

## Overview

Let `AuthenticatedClient.Do` send arbitrary requests — custom Content-Type,
additive headers, and configurable stale-token statuses — while reusing the
existing token, retry, reauth, and 429 backoff logic.

Today `Do` hardcodes `Content-Type: application/json` whenever a body is present
(client.go:238) and treats only `{401, 403}` as signals to clear the token
(client.go:252). On those statuses today, `Do` clears the token but returns the
response immediately — there is no in-call retry, so callers see the stale-auth
response themselves. Callers cannot send non-JSON payloads, set custom headers,
or recover from PocketBase's rule-check 404 quirk where an expired token
surfaces as `404 Not Found` instead of `401`.

This plan adds a variadic `...DoOption` parameter to `Do` (Option A from the
brainstorm) and changes stale-auth handling: when a response status is in
`cfg.authStaleStatuses`, `Do` will clear the token and retry the request (up to
`maxRetries`) instead of returning that response directly. This is a behavior
change for the existing `{401, 403}` defaults — callers with `WithRetry(>=1)`
will now see one extra attempt after a stale-auth response. Callers with the
default `maxRetries == 0` see no behavior change (one attempt, no retry).

The `AuthenticatedClient` interface signature changes — the variadic addition
keeps direct call sites compiling, but every concrete *implementer* of the
interface in this repo must be updated. Module is tagged `v0.1.0` to signal the
interface break.

## Context (from discovery)

- Module path: `github.com/eqr/pbclient` (no `/vN` suffix → v0; bump to `v0.1.0`
  is a git tag, no path change required).
- Files relevant to the change:
  - `client.go` — `AuthenticatedClient` interface (lines 31–33), `Do` impl
    (lines 201–268), hardcoded `Content-Type` (line 238), stale-status check
    (line 252).
  - `client_test.go` — extend.
  - `testpb/server_integration.go` — contains `tokenClientAdapter` (line 173)
    that implements `AuthenticatedClient.Do` (line 179). This is **public
    surface**: returned by `Server.ClientWithToken`/`ClientForRecord`/
    `SuperuserClient` (lines 153, 162, 168).
  - `migrations/runner_test.go` — contains `httpClientAdapter` (line 449) that
    implements `AuthenticatedClient.Do` (line 454). This is test-only.
  - `README.md` — document new options.
- In-repo *callers* of `Do` (variadic addition keeps them source-compatible):
  - `kv.go` (5 sites)
  - `repository.go` (6 sites)
  - `migrations/runner.go` (2 sites)
  - `migrations/consumer_offsets.go` (3 sites)
  - `examples/consumer_example.go`, `examples/kv_example.go`,
    `examples/repository_example.go`
- Pattern in repo: existing functional options (`WithHTTPClient`, `WithLogger`,
  `WithTimeout`, `WithRetry`) follow the `func(*client)` shape — `DoOption`
  mirrors that shape with `func(*doConfig)`.

## Development Approach

- **testing approach**: Regular (code first, then tests within each task).
- complete each task fully before moving to the next.
- make small, focused changes.
- **CRITICAL: every task MUST include new/updated tests** for code changes in
  that task.
- **CRITICAL: all tests must pass before starting next task.**
- **CRITICAL: update this plan file when scope changes during implementation.**
- run tests after each change.
- preserve existing default behavior **except for the documented stale-auth
  retry change**: bodyless requests still send no Content-Type; bodied
  requests still default to `application/json`; default stale statuses remain
  `{401, 403}` but now trigger a retry attempt instead of an immediate return.

## Testing Strategy

- **unit tests**: required for every task. Use the existing `httptest.Server`
  pattern from `client_test.go`. Test cases:
  - constructors: `WithContentType`, `WithHeader`, `WithAuthStaleStatuses`
    correctly mutate `doConfig`.
  - `Do` with no opts and `maxRetries == 0`: behavior identical to today
    (default Content-Type for bodies, default stale statuses, single attempt).
  - `Do` with no opts and `WithRetry(1, …)`: server returns 401 then 200 →
    final response is 200, token re-minted (this is the new behavior).
  - `WithContentType("text/plain")`: server sees `text/plain`.
  - `WithContentType("")` with body: no `Content-Type` header is sent.
  - `WithHeader("X-Foo", "a")` plus `WithHeader("X-Foo", "b")`: server sees
    both values (Add semantics for unreserved keys).
  - `WithHeader("Authorization", "Custom")`: caller value replaces the
    default `Bearer …` (Set semantics for reserved keys; "caller wins"
    rule).
  - Repeated `WithHeader("Authorization", "A")` then
    `WithHeader("Authorization", "B")`: wire has only `B` (last-wins for
    reserved keys).
  - `WithHeader("Content-Type", "application/xml")`: equivalent to
    `WithContentType("application/xml")` — caller value replaces default.
  - Repeated `WithHeader("Content-Type", …)`: last value wins; verify
    parity with a `WithContentType(lastValue)` invocation.
  - `WithAuthStaleStatuses(401, 403, 404)` + `WithRetry(1, …)`: server
    returns 404 first, then 200 → final response is 200, token re-minted.
  - `WithAuthStaleStatuses()` (empty) + `WithRetry(1, …)`: a 401 response is
    surfaced as-is, token NOT cleared (opt-out path).
  - Default `Do` with 404: token is **not** cleared (regression guard).
- **testpb integration tests**: required for the `tokenClientAdapter` update
  (Task 4). Use a real embedded server.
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
`Do`:

1. Build `cfg` from defaults + applied opts at the top.
2. Replace the hardcoded `Content-Type` set with a `cfg.contentType`-driven
   set.
3. After Authorization, apply `cfg.extraHeaders` using "caller wins"
   semantics:
   - For **reserved keys** (`Authorization`, `Content-Type`):
     last-value-wins. `WithHeader` uses `Set` semantics at construction
     time, so repeated `WithHeader("Authorization", …)` calls collapse to
     the final value on the wire. `WithHeader("Content-Type", v)` is
     therefore equivalent to `WithContentType(v)`.
   - For **unreserved keys** (everything else): additive. Multiple
     `WithHeader("X-Foo", …)` calls accumulate so both values arrive on
     the wire.
   - Either way, a `WithHeader` value for any key replaces whatever
     defaults the client had set for that key.
4. Replace the `{401, 403}` literal check with a `cfg.authStaleStatuses`
   membership test, and on a hit: `clearToken`, close the response body, and
   `continue` the retry loop (bounded by `maxRetries`). When `maxRetries == 0`
   the stale response is returned to the caller as it is today.

Auth/reauth (`ensureAuthenticated` is called at the top of every loop
iteration), 429 backoff, body buffering, and ctx propagation are untouched.

The `AuthenticatedClient` interface gains `opts ...DoOption` on `Do`. This is
a breaking change for *implementers* — any concrete `Do` method in this repo
or in downstream consumers must update its signature. Variadic params are
optional at call sites, so direct callers of the interface keep compiling.

In-repo implementers that must change:

- `testpb/server_integration.go`'s `tokenClientAdapter` — public surface,
  must honor `WithContentType` and `WithHeader` to keep semantics consistent
  with the canonical `Do`. `WithAuthStaleStatuses` is a documented no-op
  there because the adapter has no token-refresh lifecycle.
- `migrations/runner_test.go`'s `httpClientAdapter` — test scaffolding;
  widen the signature and ignore opts (test-only, no semantic surface).

A small unexported helper `applyDoConfig(req *http.Request, cfg *doConfig)`
in `client.go` will encapsulate Content-Type + extraHeaders application so
both `authenticatedClient.Do` and `tokenClientAdapter.Do` can call it. This
prefers a single shared helper over duplicated logic given two real call
sites and a contract that should not drift.

## Technical Details

### Types (additions to `client.go`)

```go
// DoOption configures a single Do invocation.
type DoOption func(*doConfig)

// doConfig is the per-request configuration assembled from DoOptions.
type doConfig struct {
    contentType       string   // "" means do not set Content-Type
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

`contentTypeSet` is **not** needed: `defaultDoConfig(true).contentType =
"application/json"` and `WithContentType("")` overwrites that to `""`. The
single check `cfg.contentType != ""` distinguishes "send" from "skip" without
extra state.

### Constructors

```go
func WithContentType(ct string) DoOption {
    return func(c *doConfig) { c.contentType = ct }
}

// reservedHeaderKeys are headers whose semantics are single-value per HTTP
// spec; WithHeader uses Set for these so repeated calls collapse to the
// final value rather than accumulating.
var reservedHeaderKeys = map[string]struct{}{
    "Authorization": {},
    "Content-Type":  {},
}

func WithHeader(k, v string) DoOption {
    return func(c *doConfig) {
        if _, reserved := reservedHeaderKeys[http.CanonicalHeaderKey(k)]; reserved {
            c.extraHeaders.Set(k, v)
        } else {
            c.extraHeaders.Add(k, v)
        }
    }
}

func WithAuthStaleStatuses(codes ...int) DoOption {
    return func(c *doConfig) {
        c.authStaleStatuses = append(c.authStaleStatuses[:0:0], codes...)
    }
}
```

`WithAuthStaleStatuses` replaces (not extends) the defaults. Passing
`(401, 403, 404)` opts into the PB rule-check 404 quirk. Passing `()`
disables stale-token detection entirely.

### Helper

```go
// applyDoConfig sets Content-Type from cfg.contentType (when non-empty) and
// merges cfg.extraHeaders into req.Header. Any key present in extraHeaders
// replaces whatever is on req.Header for that key. Reserved keys
// (Authorization, Content-Type) only ever hold a single value in
// extraHeaders because WithHeader uses Set for them at construction time;
// unreserved keys may hold multiple values and all of them arrive on the
// wire.
//
// Caller is responsible for setting Authorization (if any) BEFORE invoking
// applyDoConfig, so an extraHeaders entry for "Authorization" can override.
func applyDoConfig(req *http.Request, cfg *doConfig) {
    if cfg.contentType != "" {
        req.Header.Set("Content-Type", cfg.contentType)
    }
    for k, vs := range cfg.extraHeaders {
        req.Header.Del(k)
        for _, v := range vs {
            req.Header.Add(k, v)
        }
    }
}
```

The `Del`+`Add` pattern handles both shapes uniformly: for reserved keys,
`extraHeaders` only holds one value (because `WithHeader` already collapsed
repeats via `Set`), so `Del`+`Add` produces a single wire value; for
unreserved keys, `Del`+`Add` of every accumulated value preserves
multi-value semantics.

### Interface change

```go
type AuthenticatedClient interface {
    Do(ctx context.Context, method, path string, body io.Reader, opts ...DoOption) (*http.Response, error)
}
```

### `authenticatedClient.Do` impl changes

In the existing impl (client.go:201–268):

1. After buffering `bodyBytes`, build `cfg := defaultDoConfig(bodyBytes != nil)`,
   then apply each non-nil opt.
2. Inside the per-attempt block, after `req` is built and Authorization is set,
   call `applyDoConfig(req, &cfg)`.
3. Replace the literal `{401, 403}` check with: `if containsInt(cfg.authStaleStatuses, resp.StatusCode) { ac.clearToken(); if attempt < attempts { resp.Body.Close(); if waitErr := ac.wait(ctx, attempt); waitErr != nil { return nil, waitErr }; continue } }`.
   Use the same `wait()` backoff as the existing 429 path — auth recovery is
   bounded by `maxRetries`, identical to other retry classes.
4. Drop the existing standalone `clearToken` block (now folded into the
   stale-status path).
5. Remove the inline `if bodyBytes != nil { req.Header.Set("Content-Type", "application/json") }`.

### `tokenClientAdapter.Do` (testpb/server_integration.go) changes

```go
func (c tokenClientAdapter) Do(
    ctx context.Context, method, path string, body io.Reader, opts ...pbclient.DoOption,
) (*http.Response, error) {
    req, err := http.NewRequestWithContext(ctx, method, c.baseURL+"/"+strings.TrimLeft(path, "/"), body)
    if err != nil {
        return nil, err
    }
    if c.token != "" {
        req.Header.Set("Authorization", "Bearer "+c.token)
    }
    cfg := pbclient.NewDoConfig(body != nil)  // exported helper for adapters
    for _, o := range opts {
        if o != nil { o.Apply(&cfg) }  // see note below
    }
    pbclient.ApplyDoConfig(req, &cfg)
    return c.hc.Do(req)
}
```

Adapters live outside the `pbclient` package, so the helper and constructor
must be exported, OR `tokenClientAdapter` must move into the `pbclient`
package. Two viable shapes — pick during Task 1:

- **Shape A**: export `NewDoConfig(hasBody bool) DoConfig`, `ApplyDoConfig(req, *DoConfig)`,
  and `(DoOption).Apply(*DoConfig)` so adapters in other packages can apply
  options. Adds public surface but keeps `testpb` decoupled.
- **Shape B**: keep `doConfig` / helper unexported and export only a
  convenience function `pbclient.PrepareRequest(req *http.Request, hasBody bool, opts ...DoOption)`
  that internally builds the cfg and applies it. Smaller public surface;
  adapters call one function.

Shape B is recommended (less public surface, single entry point). The
tokenClientAdapter call becomes:

```go
pbclient.PrepareRequest(req, body != nil, opts...)
```

`WithAuthStaleStatuses` is a documented no-op for `tokenClientAdapter`
(godoc on `ClientWithToken` will note this).

### `httpClientAdapter.Do` (migrations/runner_test.go) changes

Test scaffolding only. Widen the signature, ignore `opts`:

```go
func (a httpClientAdapter) Do(
    ctx context.Context, method, path string, body io.Reader, _ ...pbclient.DoOption,
) (*http.Response, error) {
    // unchanged body
}
```

### Versioning

- Module path stays `github.com/eqr/pbclient` (currently v0).
- Tag `v0.1.0` after merge — interface break within v0 warrants a minor bump.

## What Goes Where

- **Implementation Steps** (`[ ]` checkboxes): all code, tests, and README
  changes within this repo.
- **Post-Completion** (no checkboxes): tagging `v0.1.0` in git, notifying any
  external consumers that *implement* the interface.

## Implementation Steps

### Task 1: Add `doConfig`, `DoOption`, constructors, and `PrepareRequest`

**Files:**
- Modify: `/Users/eqr/code/pbclient/client.go`
- Modify: `/Users/eqr/code/pbclient/client_test.go`

- [x] add `doConfig` struct, `DoOption` type, and `defaultDoConfig(hasBody bool)`
      to `client.go` (place near the existing option types).
- [x] add `WithContentType`, `WithHeader`, `WithAuthStaleStatuses` constructors.
- [x] add unexported helper `applyDoConfig(req *http.Request, cfg *doConfig)`.
- [x] add exported `PrepareRequest(req *http.Request, hasBody bool, opts ...DoOption)`
      that builds `defaultDoConfig(hasBody)`, applies each non-nil opt, then
      calls `applyDoConfig`. This is the single entry point external adapters
      use.
- [x] write tests in `client_test.go` exercising:
      - each constructor mutates `doConfig` correctly:
        - `WithHeader("X-Foo","a")` + `WithHeader("X-Foo","b")` →
          `extraHeaders["X-Foo"] = ["a","b"]` (Add for unreserved).
        - `WithHeader("Authorization","A")` +
          `WithHeader("Authorization","B")` →
          `extraHeaders["Authorization"] = ["B"]` (Set for reserved).
        - `WithHeader("content-type","X")` +
          `WithHeader("Content-Type","Y")` →
          `extraHeaders.Get("Content-Type") == "Y"` (canonicalized; Set for
          reserved).
        - empty-args `WithAuthStaleStatuses()` → empty slice.
        - replacement semantics: `WithAuthStaleStatuses(404)` on top of
          defaults overrides, not appends.
      - `PrepareRequest` with no opts and `hasBody=true`: req gets
        `Content-Type: application/json`.
      - `PrepareRequest` with `WithContentType("")` and `hasBody=true`: req
        has no `Content-Type` header.
      - `PrepareRequest` with `WithHeader("X-Foo","a")`+`WithHeader("X-Foo","b")`:
        req has two `X-Foo` values.
      - `PrepareRequest` with `WithHeader("Authorization","Custom")` after
        Authorization is pre-set on the req: caller value wins, single
        value on the wire.
      - `PrepareRequest` with two `WithHeader("Authorization", …)` calls:
        wire has exactly one Authorization value (the last one).
      - `PrepareRequest` parity: `WithHeader("Content-Type","application/xml")`
        and `WithContentType("application/xml")` produce identical
        `req.Header.Values("Content-Type")` output.
- [x] run tests: `go test ./...` — must pass before next task.

### Task 2: Wire `doConfig` into `authenticatedClient.Do`, change stale-auth to retry

**Files:**
- Modify: `/Users/eqr/code/pbclient/client.go`
- Modify: `/Users/eqr/code/pbclient/client_test.go`

- [x] change the `AuthenticatedClient.Do` interface method signature
      (client.go:32) to accept `opts ...DoOption`.
- [x] change the `authenticatedClient.Do` impl signature (client.go:201) to
      match.
- [x] inside `Do`, build `cfg := defaultDoConfig(bodyBytes != nil)` and apply
      each non-nil opt before the retry loop.
- [x] remove the inline `Content-Type` set (client.go:237–239).
- [x] after the Authorization header is set on each iteration, call
      `applyDoConfig(req, &cfg)`.
- [x] replace the `{401, 403}` literal check (client.go:252) with a
      stale-status retry: on hit → `clearToken`, and if `attempt < attempts`,
      close body, `wait`, `continue`; otherwise return the response.
- [x] write a regression test: default `Do` (no opts) with `maxRetries == 0`
      against a 401 — token is cleared, the 401 response is returned to the
      caller (current behavior preserved when no retries configured).
- [x] write a NEW behavior test: default `Do` with `WithRetry(1, …)` against
      a server that returns 401 then 200 — final response is 200, the
      token-mint endpoint is hit twice (once initial, once after stale
      auth).
- [x] write a regression test: default `Do` against a 404 — token is **not**
      cleared (default stale set is `{401, 403}` only).
- [x] run tests: `go test ./...` — must pass before next task.

### Task 3: Update in-repo `AuthenticatedClient` implementers

**Files:**
- Modify: `/Users/eqr/code/pbclient/testpb/server_integration.go`
- Modify: `/Users/eqr/code/pbclient/migrations/runner_test.go`

- [x] update `tokenClientAdapter.Do` (server_integration.go:179) to accept
      `opts ...pbclient.DoOption`. After setting Authorization, call
      `pbclient.PrepareRequest(req, body != nil, opts...)`.
- [x] add a godoc comment on **all three** entry points
      (`Server.ClientWithToken`, `Server.ClientForRecord`,
      `Server.SuperuserClient`) noting that `WithAuthStaleStatuses` is a
      no-op for clients returned from these constructors because the
      adapter has no token-refresh lifecycle. Same wording on each so a
      user landing on any one of them sees the caveat.
- [x] update `httpClientAdapter.Do` (runner_test.go:454) to accept
      `_ ...pbclient.DoOption` (signature only — opts ignored, test-only
      scaffolding).
- [x] write a testpb integration test in `testpb/server_integration_test.go`
      (or extend an existing one) verifying that
      `srv.SuperuserClient(t, …).Do(ctx, …, WithHeader("X-Custom","val"))`
      causes the embedded server to receive the `X-Custom` header. Use a
      short-lived test handler if needed.
- [x] write a testpb integration test verifying
      `WithContentType("application/xml")` is honored on the wire.
- [x] run tests: `go test ./...` — must pass before next task.

### Task 4: Tests for each option's effect through the canonical `Do`

**Files:**
- Modify: `/Users/eqr/code/pbclient/client_test.go`

- [x] table-driven test for `WithContentType` through `Do`: case
      `"text/plain"` → server sees `text/plain`; case `""` with body → no
      `Content-Type` header sent; case unspecified with body →
      `application/json` (default).
- [x] test for `WithHeader` accumulation through `Do`: two calls with same
      key produce two values on the wire; two calls with different keys
      both arrive.
- [x] test for `WithHeader("Authorization", …)` through `Do`: the caller
      value replaces the default `Bearer <token>` on the wire (single
      value).
- [x] test for repeated `WithHeader("Authorization", …)` through `Do`:
      wire has exactly one Authorization value (the last one).
- [x] test for `WithHeader("Content-Type", …)` ≡ `WithContentType(…)`
      parity through `Do`: both produce the same wire `Content-Type`.
- [x] test for `WithAuthStaleStatuses(401, 403, 404)` + `WithRetry(1, …)`:
      server returns 404 first, then 200 → final response is 200; token
      mint endpoint hit twice.
- [x] test for `WithAuthStaleStatuses()` (empty) + `WithRetry(1, …)`: a 401
      response is surfaced to the caller as-is; token is NOT cleared
      (opt-out path).
- [x] run tests: `go test ./...` — must pass before next task.

### Task 5: Verify acceptance criteria and full suite

**Files:**
- (no code changes expected)

- [x] run `go build ./...` — confirms `kv.go`, `repository.go`,
      `migrations/runner.go`, `migrations/consumer_offsets.go`, and
      `examples/*.go` all still compile against the new variadic `Do`
      (callers, not implementers).
- [x] run `go vet ./...`.
- [x] run full test suite: `go test ./...` (includes testpb integration).
- [x] (no new tests in this task — verification-only.)

### Task 6: README update and plan archival

**Files:**
- Modify: `/Users/eqr/code/pbclient/README.md`
- Create: `/Users/eqr/code/pbclient/docs/plans/completed/` (directory)
- Move: this plan → `docs/plans/completed/20260501-do-options.md`

- [ ] document `WithContentType`, `WithHeader`, `WithAuthStaleStatuses`,
      and `PrepareRequest` in `README.md` with a short usage example
      showing all three options together. Spell out the rules explicitly:
      - "caller wins" for `WithHeader` collisions (reserved keys
        Authorization/Content-Type collapse to last value via Set;
        unreserved keys accumulate via Add).
      - `WithHeader("Content-Type", v)` is equivalent to
        `WithContentType(v)`.
- [ ] in the testpb section of README, add a clearly-marked caveat that
      clients returned by `Server.ClientWithToken`,
      `Server.ClientForRecord`, and `Server.SuperuserClient` honor
      `WithContentType` and `WithHeader` but treat `WithAuthStaleStatuses`
      as a no-op (no token-refresh lifecycle in the adapter).
- [ ] note the v0.1.0 interface change and the new stale-auth retry
      behavior in README.
- [ ] mark all task checkboxes `[x]` in this plan file.
- [ ] `mkdir -p docs/plans/completed` (does not exist yet).
- [ ] move this plan to `docs/plans/completed/`.

## Post-Completion

*Items requiring manual intervention or external systems — no checkboxes,
informational only.*

**Release**:
- After merge, tag the module: `git tag v0.1.0 && git push origin v0.1.0`.
- This is a breaking change for anyone who **implements**
  `AuthenticatedClient` (e.g., test mocks). It is non-breaking for direct
  call sites of `Do` because the new parameter is variadic.
- It is also a behavior change for callers who use `WithRetry(>=1)`: a
  401/403 response that previously returned to the caller now triggers one
  retry attempt after a token clear. Document prominently in the release
  notes.

**External system updates**:
- Notify any downstream consumers (if any exist outside this repo) that the
  `AuthenticatedClient.Do` interface gained a variadic parameter and that
  401/403 retry behavior changed; mocks must update their signature.
