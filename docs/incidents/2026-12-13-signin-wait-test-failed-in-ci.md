# The password reset didn't deploy: a sign-in test was too strict about time

2026-12-13 · Status: Fixed in the test and in how waits are worded (`upToSecond` and `waitWords`, `internal/cp/throttle.go`)

## What happened

The password reset ([0043](../decisions/0043-reset-a-forgotten-password.md), PR 28) was merged into `dev` before CI finished. CI then failed on the PR and on `dev`, both times in one test:

```
--- FAIL: TestSigninWaitsAfterWrongPasswords (8.58s)
    passwordreset_test.go:318: after five wrong passwords: 429 "too many wrong passwords: reset your password, or wait: try again in 29 seconds"
```

Automatic deploys take only a `dev` tip whose CI passed ([operations](../operations.md#automatic-deploys)), so nothing went live. The server stayed on the previous commit. On it, `POST /api/v1/password/look` answered 405 and the providers had no `reset`.

## Why

The wait is counted from the last wrong password. The test expected "30 seconds" on the next try. That held on a laptop, where the try came within half a second. In CI, with `-race`, more than half a second passed, so the 29.4 seconds left were rounded down to "29 seconds".

Rounding to the nearest second was also wrong for people: told "29 seconds" with 29.4 left, a try made then is refused again.

## Fix

- Waits round up: to the second under a minute, to the minute above, and the same for `Retry-After`. A try made when the message says is never early. "1 second" is singular. `TestWaitWords` covers this.
- The test accepts "20" to "30 seconds", and "1 minute" or "50" to "59 seconds" for the doubled wait, so a slow machine still passes.

## Lesson

A test that reads a clock should allow for slow machines; CI with `-race` is several times slower than a laptop. A PR that deploys on merge should be merged only after its checks pass.
