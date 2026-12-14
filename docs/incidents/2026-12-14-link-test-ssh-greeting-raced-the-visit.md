# A VPS link test failed in CI: an SSH greeting raced the visit

2026-12-14 · Status: Fixed in how a failed visit is worded (`linkErrorText`, `internal/cp/links.go`)

## What happened

CI failed on PR 27 (the VPS network) right after dev was merged into it. The failing test was one that had passed many times before:

```
--- FAIL: TestVPSLinks (5.83s)
    links_test.go:248: not a website: 502 ... This site can't be reached right now ...
    its machine couldn't carry the visit (readLoopPeekFailLocked: %!w(<nil>)). Try again in a minute.
```

The same commit passed on a laptop, and the run before it passed in CI. Nothing went live, because PR branches don't deploy.

## Why

The test shares a port where an SSH-like program listens, and expects the page "Port 2222 of box isn't a website". SSH servers talk first: they send a greeting as soon as someone connects.

Go's HTTP client starts reading a new connection before it sends the request. Two things can then happen:

- **Usually,** the request goes out first. The greeting then arrives as the answer, and Go says `malformed HTTP response`. The link page had words for that: "isn't a website".
- **Sometimes,** the greeting arrives before the request leaves. CI with `-race` is slower, so this happens more often there. Go then says `readLoopPeekFailLocked: %!w(<nil>)`. The link page had no words for that, so it showed the general "can't be reached right now" page, with that error inside it.

A real visitor to an SSH, mail or database port could see the same confusing page.

## Fix

- `linkErrorText` treats the second error like the first: the program spoke before the visit was sent, so it isn't a website. It matches only when Go's error is empty (`(<nil>)`). A reset connection, which has a real error, still gets "can't be reached right now".
- `TestLinkErrorText` checks both errors directly, so the wording no longer depends on which side wins the race.

## Lesson

When a test talks to a real network program, it can take either of two paths. Test each path's wording on its own, not only the one that a fast machine happens to take.
