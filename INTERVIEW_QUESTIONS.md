# E-Library API — 50 Interview Study Questions

---

## Section 1 — Architecture & Package Design

**Q1. Walk me through the full request lifecycle. What happens from the moment an HTTP request arrives to when the response is sent?**

```
HTTP Request
  → middleware.Logging (wraps everything, records start time)
    → http.ServeMux (matches method + path pattern)
      → Handler method (decodes body / validates query params)
        → validator.Validate() (400 if invalid)
          → service method (applies business rules)
            → repository method (reads/writes in-memory store under mutex)
          ← returns domain value or sentinel error
        ← service error mapped to HTTP status code
      ← respond.JSON() or respond.Error() writes response
  → middleware.Logging logs method, path, status, latency_ms
```

---

**Q2. What does each package own? Why is this separation important?**

| Package | Owns |
|---|---|
| `models` | Data shapes (`BookDetail`, `LoanDetail`) — no logic |
| `repository` | In-memory store, concurrency primitives, storage errors |
| `service` | Business rules, loan durations, domain-level errors |
| `validator` | Request parsing, field presence checks |
| `handlers` | HTTP decoding, error-to-status mapping, response writing |
| `middleware` | Cross-cutting concerns (logging) |
| `routes` | Mux creation, route registration, middleware chaining |
| `respond` | Response formatting consistency |

Separation ensures each package can be tested, swapped, and reasoned about independently (Single Responsibility Principle).

---

**Q3. `main.go` calls `handlers.NewHandler(svc, svc, logger)` — why is the same value passed twice?**

`svc` is a `*libraryService` which satisfies both `BookService` and `LoanService`. The handler accepts them as separate interfaces (`books service.BookService`, `loans service.LoanService`) so it only has access to the methods it actually needs. Passing `svc` twice is not a bug — it's two interface views of one concrete value. This enforces the Interface Segregation Principle.

---

**Q4. What is the `Registrar` interface and why does the router use it instead of just calling `h.Register(mux)` directly?**

```go
type Registrar interface {
    Register(mux *http.ServeMux)
}
```

`NewRouter` accepts `...Registrar`, so it never imports any handler package. Adding a new feature group (e.g., `usersHandler`) only requires implementing `Register` and passing it in — the router itself never changes. This is the Open/Closed Principle: open for extension, closed for modification.

---

**Q5. Why is `libraryService` unexported but `New()` returns the `Library` interface?**

Callers get only the interface surface, not the concrete type. This hides implementation details (e.g., the `store` field, private methods) and prevents callers from depending on unexported fields. If the struct changes internally, callers are unaffected as long as the interface is satisfied.

---

**Q6. Explain the Dependency Inversion Principle as applied in this codebase.**

- Handlers depend on `service.BookService` / `service.LoanService` (interfaces), not `*libraryService`
- Service depends on `repository.Store` (interface), not `*LibraryStore`
- High-level modules (handlers) do not depend on low-level modules (store) — both depend on abstractions
- Result: you can replace the storage backend without touching handlers, and test handlers without a real store

---

## Section 2 — Concurrency & Mutex

**Q7. Why is `sync.RWMutex` used instead of `sync.Mutex`?**

`RWMutex` distinguishes between read and write operations:
- `RLock()` — multiple goroutines can hold it simultaneously (concurrent reads are safe)
- `Lock()` — exclusive, blocks all other readers and writers

`GetBook()` uses `RLock` so many concurrent requests can read book data without contention. All mutations use `Lock`. A plain `Mutex` would serialize even harmless concurrent reads.

---

**Q8. `GetBook()` does something unusual — it releases the lock before the `if !ok` check. Why is this safe?**

```go
func (s *LibraryStore) GetBook(title string) (models.BookDetail, error) {
    s.mu.RLock()
    b, ok := s.books[title]
    var snap models.BookDetail
    if ok {
        snap = *b   // copy the value under the lock
    }
    s.mu.RUnlock()  // lock released here

    if !ok {        // checking local variable — no shared state involved
        return models.BookDetail{}, ErrBookNotFound
    }
    return snap, nil
}
```

`ok` and `snap` are local variables on the stack. After `RUnlock`, no shared state is touched. The check `if !ok` reads only from the local variable, which is thread-safe by definition.

---

**Q9. What is a TOCTOU race? How does `CreateLoan()` prevent it?**

TOCTOU = Time-of-Check-Time-of-Use. Example without the lock:
1. Goroutine A checks `AvailableCopies == 1` → passes
2. Goroutine B checks `AvailableCopies == 1` → passes
3. Goroutine A decrements → 0
4. Goroutine B decrements → -1 (stock corrupted)

`CreateLoan()` holds a write lock for the entire sequence: check stock → check duplicate → decrement → store loan. No other goroutine can interleave, so the check and the action are atomic.

---

**Q10. Why does `GetBook()` copy `*BookDetail` into a value (`snap = *b`) instead of returning the pointer directly?**

`s.books` stores `*BookDetail`. If the pointer were returned and the caller read `book.AvailableCopies` after the lock was released, a concurrent `CreateLoan()` or `IncrementStock()` could write to the same memory simultaneously — a data race. The value copy is a snapshot taken under the lock. The caller gets a consistent, immutable view.

---

**Q11. `UpdateLoanExpiry()` stores `loans[key] = loan` to save the updated record. Why is this necessary given that `loans` stores value types?**

Go maps store values, not pointers (for `map[string]LoanDetail`). When you do `loan := s.loans[key]`, you get a *copy*. Modifying `loan.ReturnDate` modifies the local copy, not the map entry. You must write it back with `s.loans[key] = loan` for the change to persist.

---

**Q12. What would happen if you ran `go test -race ./...`? What does the race detector actually do?**

The race detector instruments all memory reads and writes at compile time. At runtime, it tracks which goroutine last wrote each memory location. If two goroutines access the same location concurrently and at least one is a write, it reports a race condition with a full stack trace. It catches bugs that regular tests miss because races are non-deterministic — they may only manifest under specific scheduling. This codebase passes `-race` because all shared state goes through `sync.RWMutex`.

---

## Section 3 — Business Logic & Service Layer

**Q13. Where are loan durations defined and why are they constants, not variables?**

```go
const (
    loanDurationDays = 28
    extensionDays    = 21
)
```

In `service/service.go`. Constants:
- Cannot be accidentally reassigned at runtime
- Are inlined by the compiler (no memory allocation)
- Document intent — a future reader knows these are fixed business rules, not configurable values
- Are the single source of truth; changing them propagates everywhere automatically

---

**Q14. Trace the full code path for `POST /Borrow` from handler to store.**

1. `Handler.BorrowBook()` decodes JSON body into `validator.BorrowRequest`
2. `req.Validate()` checks name and title are non-empty
3. `h.loans.BorrowBook(req.Name, req.Title)` calls the service
4. `libraryService.BorrowBook()` builds a `LoanDetail` with `LoanDate = now`, `ReturnDate = now + 28 days`
5. `s.store.CreateLoan(loan)` is called on the repository
6. Under write lock: checks book exists → checks stock > 0 → checks no duplicate loan → decrements `AvailableCopies` → stores loan
7. Returns up the stack; handler writes 201 with the loan JSON

---

**Q15. Why does `ReturnBook()` return HTTP 200 even when `ErrStockRestoreFailed` occurs?**

The operation is split into two steps: delete the loan, then restore stock. If the loan is successfully deleted but stock restoration fails (e.g., the book was somehow removed), the borrower's obligation is fulfilled — they no longer have the book. Returning 500 would mislead the client into retrying a return that already completed, potentially causing confusion. The stock issue is an internal data inconsistency, logged for operators to investigate, not a client error.

---

**Q16. What are sentinel errors and why does this project define them at two separate layers (repository and service)?**

Sentinel errors are package-level `var` values created with `errors.New()`. Matching with `errors.Is()` checks identity, not string content.

Two layers:
- `repository` errors (`ErrBookNotFound`, `ErrDuplicateLoan`, etc.) are storage-level concerns
- `service` errors are domain-level concerns, independent of storage implementation

If the storage backend changes to PostgreSQL, the service still returns the same domain errors. Handlers only import the service package's errors — they never see repository internals. Swapping storage doesn't break handlers.

---

**Q17. Why does the service use `errors.Is()` to check repository errors instead of direct `==`?**

`errors.Is()` unwraps error chains. If a future change wraps a repository error:
```go
return fmt.Errorf("CreateLoan: %w", repository.ErrNoStock)
```
Direct `==` would fail to match. `errors.Is()` traverses the `%w` chain and matches correctly. It's future-proof error comparison.

---

**Q18. `BorrowBook()` in the service builds the `LoanDetail` with dates before calling the store. Why is date calculation the service's responsibility, not the repository's?**

The repository is a dumb storage layer — it persists what it's given. Business rules like "loans last 28 days" belong in the service layer. If date logic were in the repository, changing the loan duration would require modifying the storage layer, violating separation of concerns. The service owns all domain decisions.

---

## Section 4 — Repository & Data Structures

**Q19. Why is the loan composite key `name + "\x00" + title` instead of `name + title`?**

Without a separator, two different (name, title) pairs can collide:
- `("Alice", "BookTitle")` → `"AliceBookTitle"`
- `("AliceBook", "Title")` → `"AliceBookTitle"` ← same key, wrong match

The null byte `\x00` cannot appear in valid UTF-8 user input:
- `("Alice", "BookTitle")` → `"Alice\x00BookTitle"`
- `("AliceBook", "Title")` → `"AliceBook\x00Title"` ← distinct

---

**Q20. Why are books stored as `map[string]*BookDetail` (pointer) but loans as `map[string]LoanDetail` (value)?**

**Books (pointer):** Need in-place mutation. `book.AvailableCopies--` modifies the map entry directly through the pointer. Without the pointer, you'd need to read, modify, and write back on every borrow/return.

**Loans (value):** Always fully replaced on update (`s.loans[key] = loan`). Value semantics are simpler — no pointer-related bugs, no risk of accidentally mutating the stored value through an escaped pointer.

---

**Q21. What is the time complexity for loan lookup, and why does it matter?**

O(1) average for `map` lookup by composite key. A slice of `LoanDetail` would require O(n) linear scan. For a library with thousands of concurrent loans, every `/Extend` and `/Return` call would get slower as the loan list grows. The map design keeps operations constant regardless of scale.

---

**Q22. `AddBook()` takes `book models.BookDetail` by value but stores `&book`. Is this safe? What would happen if you stored `&b` in a range loop?**

`AddBook` receives `book` as a copy on the stack. `&book` takes the address of that local copy. When the function returns, the Go garbage collector ensures this value is heap-allocated (escaped to heap). It's safe.

However, in `main.go`'s range loop:
```go
for _, b := range []models.BookDetail{...} {
    store.AddBook(b)  // passes a copy each time — safe
```
`b` is a fresh copy each iteration. If instead you did `store.AddBookPtr(&b)` in a range loop and stored the pointer, all entries would point to the same loop variable — a classic Go gotcha. This codebase avoids this by passing by value.

---

## Section 5 — HTTP Handlers & API Design

**Q23. Why does `decodeRequest()` return a `bool` instead of an `error`?**

```go
func decodeRequest(w http.ResponseWriter, r *http.Request, v any) bool {
    r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
    if err := json.NewDecoder(r.Body).Decode(v); err != nil {
        respond.Error(w, "Invalid JSON payload", http.StatusBadRequest)
        return false
    }
    return true
}
```

The function handles the error *inside itself* — it writes the 400 response directly to `w`. Returning `bool` means the handler just does `if !decodeRequest(...) { return }` with no further error handling needed. This keeps handlers clean and prevents callers from forgetting to write the error response.

---

**Q24. What HTTP status codes does this API use and why was each chosen?**

| Status | Endpoint | Reason |
|---|---|---|
| 200 OK | GET /Book, POST /Extend, POST /Return | Successful read/update |
| 201 Created | POST /Borrow | New resource (loan) was created |
| 400 Bad Request | All | Client sent invalid input (bad JSON, missing fields) |
| 404 Not Found | GET /Book, POST /Borrow, POST /Extend, POST /Return | Resource does not exist |
| 409 Conflict | POST /Borrow, POST /Extend | Valid request but conflicts with current state (no stock, duplicate loan, already extended) |
| 500 Internal Server Error | All | Unexpected server-side failure |

---

**Q25. What is `MaxBytesReader` and what attack does it prevent?**

```go
r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes) // 1 MB
```

Without a size limit, a malicious client could send a multi-gigabyte body, forcing the server to allocate memory until it crashes or slows to a halt (memory exhaustion / slowloris-style attack). `MaxBytesReader` wraps the body so reads stop and return an error after 1 MB. The decoder then returns an error, and the handler responds 400.

---

**Q26. Why does `respond.JSON()` marshal to a buffer before calling `w.WriteHeader()`?**

```go
buf, err := json.Marshal(v)
if err != nil {
    Error(w, "Internal server error", http.StatusInternalServerError)  // can still write 500
    return
}
w.Header().Set("Content-Type", "application/json")
w.WriteHeader(code)    // headers flushed here
_, _ = w.Write(buf)
```

Once `WriteHeader()` is called, the HTTP status line and headers are flushed to the network and cannot be changed. If marshaling fails *after* that, the client receives e.g. a 200 with a truncated or empty body — silent corruption. By marshaling first, any failure still allows writing a clean 500 response.

---

**Q27. `respond.Error()` uses `json.NewEncoder(w).Encode(...)` while `respond.JSON()` uses `json.Marshal()` into a buffer. Why the inconsistency and does it matter?**

`respond.Error` doesn't need buffer safety — if it's already writing an error response, there's nothing worse to fall back to. `json.NewEncoder(w).Encode()` writes directly and appends a trailing newline (encoder behaviour). `respond.JSON()` needs the buffer-first approach for safety. For error bodies (simple `{"error":"..."}` struct), marshal failure is essentially impossible, so the simpler path is fine.

---

**Q28. The `responseWriter` in `middleware.go` embeds `http.ResponseWriter`. What does embedding an interface in a struct give you?**

```go
type responseWriter struct {
    http.ResponseWriter   // embedded interface
    status int
}
```

Embedding promotes all methods of `http.ResponseWriter` to `responseWriter`. So `rw.Header()`, `rw.Write()`, `rw.WriteHeader()` all exist — the first two delegate automatically to the wrapped writer. Only `WriteHeader` is overridden to capture the status code. This is the **decorator pattern**: add behaviour around an existing interface without reimplementing every method.

---

**Q29. Why does the health check `GET /` live in `routes.go` and not in `handlers.go`?**

The health check is a router-level infrastructure concern — it doesn't depend on any book or loan service. Putting it in `handlers.go` would couple it to the `Handler` struct unnecessarily. `routes.NewRouter` owns the mux and is the right place for routes that belong to no feature group.

---

## Section 6 — Validation Layer

**Q30. Why is validation in a separate `validator` package rather than inside handlers or the service?**

- **Handlers** should only do HTTP concerns: decode, validate, call service, respond
- **Service** should only do business logic; it trusts that input is already validated
- **Validator** owns the definition of what constitutes valid input (field presence, format rules)

If validation lived in handlers, every handler would duplicate checks. If it lived in the service, the service would need to know about HTTP concepts (query params vs body fields). The validator package is reusable and testable in isolation.

---

**Q31. All three POST validators call `validateNameAndTitle()`. What design principle does this shared helper embody?**

DRY — Don't Repeat Yourself. The rule "name and title must be non-empty" is defined once. If the requirement changes (e.g., minimum length of 2), it changes in one place and propagates to all three endpoints automatically.

---

**Q32. `GetBookQuery` validates by value receiver. `BorrowRequest` also uses a value receiver. When would you use a pointer receiver instead?**

Value receivers are correct here because:
- The structs are small (one or two strings)
- `Validate()` doesn't modify the struct

Use a pointer receiver when:
- The method needs to modify the receiver's fields
- The struct is large and copying it would be expensive
- You need nil-ability (value receivers cannot be nil)

---

## Section 7 — Testing Patterns

**Q33. What is the difference between the integration tests and the mock-based unit tests? When should you use each?**

**Mock-based (unit):**
- Uses `mockBookService` / `mockLoanService` with injected function fields
- No real store, no real service — pure handler logic
- Fast, deterministic, tests error mapping and response shapes
- Use when: testing what HTTP status and body a specific service error produces

**Integration:**
- Uses `newIntegrationHandler()` — real `LibraryStore` + real `libraryService` + real `Handler`
- Verifies that all layers compose correctly and state actually changes
- Use when: testing that borrowing actually decrements stock, returning actually deletes the loan

---

**Q34. `mockBookService` stores `getBookFn func(string) (models.BookDetail, error)` as a field. Why use a function field instead of a method with a return value?**

Each test case can inject a different function, simulating different scenarios (return an error, return empty, return a specific book). If the mock only had a hardcoded return value, you'd need a separate mock struct per scenario. Function fields make the mock flexible and reusable across all test cases.

---

**Q35. What is the table-driven test pattern? Show how `nameAndTitleValidationCases` uses it.**

Define test cases as a slice of structs, then range over them with `t.Run`:
```go
for _, tc := range nameAndTitleValidationCases {
    t.Run(tc.name, func(t *testing.T) {
        rr := postJSON(h.BorrowBook, tc.body)
        assertStatus(t, rr, tc.wantStatus)
        assertErrorBody(t, rr, tc.wantError)
    })
}
```
`nameAndTitleValidationCases` defines three cases: invalid JSON, empty name, empty title. These are shared across all POST endpoint test files — the same cases run against `/Borrow`, `/Extend`, and `/Return` without duplicating test code.

---

**Q36. What is `httptest.NewRecorder()` and why is it used instead of starting a real HTTP server?**

`httptest.ResponseRecorder` implements `http.ResponseWriter` and captures the status code, headers, and body in memory. Tests can call a handler function directly (`h.BorrowBook(rr, req)`) without network overhead, without binding to a port, and without timing issues. It's faster, deterministic, and avoids port conflicts in CI.

---

**Q37. `decodeBody[T any]` uses generics. What problem does this solve compared to `decodeBody(t, rr, &result)`?**

```go
func decodeBody[T any](t *testing.T, rr *httptest.ResponseRecorder) T {
    var v T
    json.NewDecoder(rr.Body).Decode(&v)
    return v
}
```

With the generic version, callers write:
```go
loan := decodeBody[models.LoanDetail](t, rr)
```
Without generics, every caller would pass a pointer and do a type assertion. The generic version is type-safe at compile time, eliminates the need for `interface{}`, and produces cleaner test code.

---

**Q38. `mustAddBook` panics on error. Is this acceptable in tests? Why not return the error?**

`panic` in test setup is acceptable because:
- Test setup failure is a programming error, not a runtime condition
- `panic` produces a clear stack trace pointing exactly to the bad `AddBook` call
- If seeding fails, the test cannot proceed — no point returning an error and handling it in every test
- `t.Fatal` inside setup functions can behave unexpectedly when called from non-test goroutines; `panic` is simpler and universally understood

---

## Section 8 — Middleware & Logging

**Q39. How does the logging middleware capture the HTTP status code written by a handler?**

```go
type responseWriter struct {
    http.ResponseWriter
    status int
}
func (rw *responseWriter) WriteHeader(code int) {
    rw.status = code
    rw.ResponseWriter.WriteHeader(code)
}
```

It wraps the real `ResponseWriter`, overriding `WriteHeader` to intercept and save the code. After `next.ServeHTTP(rw, r)` completes, `rw.status` has the code the handler wrote. The default is `http.StatusOK` (200) to handle handlers that write a body without explicitly calling `WriteHeader`.

---

**Q40. Why is structured logging (JSON via `slog`) preferred over `fmt.Printf` for a production API?**

`fmt.Printf` produces unstructured strings. `slog` with `NewJSONHandler` emits:
```json
{"time":"2026-03-26T10:00:00Z","level":"INFO","msg":"request","method":"GET","path":"/Book","status":200,"latency_ms":3}
```
Log aggregators (Datadog, CloudWatch, Loki) can parse, filter, and alert on structured fields. You can query `status >= 500` or `latency_ms > 1000` across millions of log lines. Unstructured strings require regex parsing, which is fragile and slow.

---

**Q41. Where is the logger created and how does it flow through the application?**

In `main.go`:
```go
logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
slog.SetDefault(logger)
```
It is then passed explicitly via dependency injection:
- `service.New(store, logger)` → stored in `libraryService.logger`
- `handlers.NewHandler(svc, svc, logger)` → stored in `Handler.logger`
- `routes.NewRouter(logger, h)` → passed to `middleware.Logging(logger, mux)`

No global state is used for logging after `SetDefault` (which is a convenience for packages that use the default logger). This makes every component's logging dependency explicit and testable.

---

## Section 9 — Models & JSON

**Q42. `LoanDetail.Extended` is a `bool` with `json:"extended"`. What does this field serialize to when false, and why is `omitempty` not used?**

Without `omitempty`, `false` serializes as `"extended": false`. With `omitempty`, a false boolean would be omitted from the JSON. The API intentionally includes `"extended": false` in borrow responses so clients can always rely on the field being present and don't need to handle its absence as a special case.

---

**Q43. `time.Time` fields in `LoanDetail` have no custom JSON tag format. What format do they serialize to?**

Go's `time.Time` serializes to RFC 3339 format by default:
`"loan_date": "2026-03-26T10:00:00Z"`

This is ISO 8601 compatible and universally parseable by clients. No custom `MarshalJSON` is needed.

---

**Q44. Why are `models` defined in their own package with no logic, rather than being co-located with the service or repository?**

Models are shared across packages: repository creates them, service builds them, handlers receive them, tests assert on them. If they lived in the `service` package, the repository would need to import `service` (creating a circular import). A dedicated `models` package has no dependencies on other internal packages — it sits at the bottom of the dependency graph.

---

## Section 10 — Server Setup & Operations

**Q45. Explain the graceful shutdown mechanism in `main.go` step by step.**

```go
go func() {
    srv.ListenAndServe()  // runs in background goroutine
}()

quit := make(chan os.Signal, 1)
signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
<-quit                    // blocks until signal received

ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
defer cancel()
srv.Shutdown(ctx)         // stops accepting new connections, waits up to 5s for in-flight
```

On Ctrl-C or `kill`, the OS sends SIGINT/SIGTERM. The channel receives it. `Shutdown` stops the listener and waits for active handlers to finish. After 5 seconds it forces exit. This prevents torn responses and lost data.

---

**Q46. What are the three HTTP timeouts configured on the server and what does each protect against?**

```go
ReadTimeout:  5 * time.Second,   // max time to read the entire request (headers + body)
WriteTimeout: 10 * time.Second,  // max time to write the entire response
IdleTimeout:  60 * time.Second,  // max time a keep-alive connection can be idle
```

- `ReadTimeout`: prevents slow-read attacks where a client sends headers slowly, holding a connection open
- `WriteTimeout`: prevents stalled responses tying up goroutines indefinitely
- `IdleTimeout`: prevents idle keep-alive connections from accumulating and exhausting file descriptors

---

**Q47. How is the server port configured and what is the fallback?**

```go
port := os.Getenv("PORT")
if port == "" {
    port = "3000"
}
```

Reading from an environment variable follows 12-Factor App methodology — configuration comes from the environment, not hardcoded values. The default `3000` ensures the app works in local development without any configuration.

---

**Q48. The server goroutine calls `os.Exit(1)` if `ListenAndServe` returns a non-`ErrServerClosed` error. Why check for `ErrServerClosed` specifically?**

`ListenAndServe` always returns a non-nil error when it stops. When `Shutdown()` is called, it returns `http.ErrServerClosed` — this is expected and normal. Any other error (e.g., port already in use, permission denied) is unexpected and fatal. Without the `errors.Is(err, http.ErrServerClosed)` check, a clean shutdown would always trigger `os.Exit(1)`.

---

## Section 11 — Design Patterns & Principles

**Q49. List every SOLID principle and give a concrete example of each from this codebase.**

| Principle | Example |
|---|---|
| **S**ingle Responsibility | `respond` package only writes HTTP responses; `validator` only validates fields |
| **O**pen/Closed | `routes.NewRouter` accepts `...Registrar`; adding new endpoints doesn't change the router |
| **L**iskov Substitution | `mockBookService` can replace `*libraryService` anywhere `BookService` is expected |
| **I**nterface Segregation | `BookService` (read-only) and `LoanService` (write) are separate; handlers only import what they need |
| **D**ependency Inversion | `Handler` depends on `service.BookService` interface, not `*libraryService` concrete type |

---

**Q50. If you had to add a `DELETE /Book` endpoint, what files would you change and in what order? What would you not need to change?**

**Must add/change:**
1. `repository/repository.go` — add `DeleteBook(title string) error` to the `Store` interface and implement it (check for active loans, delete from map)
2. `service/errors.go` — add `ErrBookHasActiveLoans` sentinel error
3. `service/service.go` — add `DeleteBook` to `BookService` interface and implement it (call repo, map errors)
4. `handlers/handlers.go` — add `DeleteBook` handler method (decode, validate, call service, map errors to 404/409/200)
5. Register `DELETE /Book` in `Handler.Register()`

**No changes needed:**
- `routes/routes.go` — the router accepts `Registrar`; `Handler` already is one
- `middleware/middleware.go` — logging wraps everything automatically
- `respond/respond.go` — response helpers are reused as-is
- `models/models.go` — no new data shapes needed
- `main.go` — wiring is unchanged

This demonstrates that the architecture is genuinely open for extension.

---
