# VPS sessions never ended: podman exec waits for stdin

2026-11-15 · Status: Fixed (before release)

## What happened

Trying the first VPS end to end on the local stack, `ccloud ssh box1 'echo …'` printed its output and then never returned. Typing `exit` in a terminal would have done the same.

## How we found it

The agent's tests passed: their stand-in for podman ends when its program does. On the real stack, `ps` showed the session's `podman exec` still running after its program had finished. Then, by itself:

```bash
sleep 20 | podman exec -i C sh -c 'echo hi'     # podman 5.7: "hi" at once, returns after 20 s
```

`-it` did the same: podman returns only once its stdin closes. An SSH client started from a terminal, and a browser, keep stdin open for the whole session, so nothing ended.

**Wrong turn:** the first fix waited for fd 3 (below) to close. A new test that keeps stdin open, as podman does, showed it still hung: the process in between keeps its own copy of fd 3 open until it exits. Reading the line the wrapper writes, and not the end of the pipe, is what works.

**Second wrong turn:** with a terminal, closing podman's terminal doesn't make it exit either; the session lasted until the client's input ended. The agent now ends podman itself a second after its program has ended (nothing is left to cut). A log line with each session's length showed the agent then ends a shell's session in about a second; what remained of the 27 s in that test was OpenSSH's client, run with `-tt` on a pipe, reading its input to the end (with a keyboard it exits at once).

## Cause

`podman exec` attaches stdin and doesn't finish while it is open, even after the program in the container has ended.

## Fix

Every session's program runs under a small wrapper (`vpsWrapper` in `internal/agent/sessions.go`) that runs it with fd 3 closed, then writes its exit code to fd 3 (`podman exec --preserve-fds 1`). When that line arrives, the agent closes podman's stdin (no terminal) or hangs up and ends it (a terminal), after the last output has passed. `TestVPSSessionsEndWhileInputStaysOpen` gives the stand-in podman the same habit and checks a command, a shell on a terminal and the dashboard's terminal all end with their input open.

Checked on the local stack: a command with its input left open returned in 2.3 s with its output and exit code; the terminal's exit frame came 154 ms after `exit`.

## What we learned

A stand-in that is simpler than the real thing hides exactly this kind of problem: make it copy the real thing's awkward habits once they are known. And measure each side separately before blaming one: the agent's own timing log showed the last delay was the client's.
