# 0047. The desktop app signs in with Google and GitHub in the browser

Status: Accepted · 2026-12-25

## Problem

The website and the `meshly` command sign in with Google and GitHub ([0028](0028-sign-in-with-google-and-github.md), [0034](0034-sign-in-a-terminal-in-the-browser.md)). The desktop app (Meshly.exe, and the Mac app) only had an email and a password. Someone who made their account with Google had no password to type there, so to share a laptop they had to set one on the website first, or make a second account.

## Options

**Where Google's page opens.**

| Option | Good | Problem |
|---|---|---|
| Inside the app's own window (WebView2) | Nothing leaves the app | Google refuses sign-ins in embedded windows (`disallowed_useragent`). The app could also read the password typed there, which is why RFC 8252 tells apps to use the browser |
| **The person's own browser** | Their saved Google session and password manager work, and the app never sees either | The app must get the answer back from the browser |

**How the answer gets back to the app.**

| Option | Good | Problem |
|---|---|---|
| The device flow the `meshly` command uses (0034): the app shows a code, the browser shows it too and asks to Allow, and the app asks the server until it is answered | Built and tested already | A code to compare and an Allow click. Tried first on 2026-12-25 and turned down: it felt off next to what people know from Claude's desktop app and others, where signing in in the browser just brings you back |
| **The browser comes back to the app on `127.0.0.1` (RFC 8252's loopback redirect), with a one-time code the app trades using a PKCE verifier (RFC 7636)** | Sign in, and you're back in the app. No code, no Allow. Works on Windows and Macs with no URL scheme to register | A small sign-in path on the server, and a page the app serves to the browser |
| A `meshly://` link the browser opens | No port | Registering a URL scheme on Windows and the Mac, and a second Meshly started by the link must hand it to the first. The Mac app is a browser tab, not an app bundle |

## Decision

**The desktop app signs in the way Claude's desktop app does:** Continue with Google opens the browser, the person signs in, and the browser brings them back to the app, signed in.

1. **The app** (`cmd/meshly-desktop/browsersignin.go` in meshly-agent) makes a state and a PKCE verifier, and opens `<server>/desktop-signin?port=…&state=…&challenge=…&with=google` in the default browser. `port` is the one it already listens on, at 127.0.0.1, and `challenge` is the verifier's SHA-256 in base64url. The window shows "Continue in your browser", with **Open the browser again** and **Cancel**.
2. **The page** (`DesktopSignin` in meshly-frontend's `src/pages/auth.tsx`):
   - Someone not signed in goes straight to Google (or GitHub; Log in when that way of signing in is off), and comes back to the page.
   - Signed in just now, it goes on by itself. Already signed in from before, it shows **Continue as <name>** and **Use another account**, so the app doesn't quietly take whichever account the browser had.
3. **The server** (`internal/cp/desktopauth.go`): `POST /api/v1/desktop/authorize`, for someone signed in, stores a one-time code's hash with the challenge for two minutes. It answers with where to send the browser: `http://127.0.0.1:<port>/auth/callback?code=…&state=…`, never anywhere else.
4. **The app's callback** checks the state, and trades the code and the verifier at `POST /api/v1/desktop/token` for a desktop session (client `desktop`). The server checks the verifier against the challenge, and the code works once: any mistake uses it up. The app saves the session as a password sign-in would, and comes to the front on Windows. The browser tab says "You're signed in to Meshly", and the app goes on to share the laptop.

Also:

- **Signing in as a different account than before** forgets the laptop's earlier promise (`capacity_id`), which belonged to the other account.
- **A sign-in waits 10 minutes**, one at a time. Cancel ends it, and a callback after that is refused.

## Why

It is what people already know from desktop apps, and it is the shortest way: sign in, and you're back. The loopback redirect is the standard for apps (RFC 8252). It needs no URL scheme, and the app already listens on 127.0.0.1. The other pieces close the holes:

- **PKCE:** a code that leaks, through a browser's history or another program on the computer, is useless without the verifier, which never leaves the app.
- **The state:** another web page can't sign the app in as someone else.
- **The fixed `127.0.0.1` target:** a code never goes to a website.
- **Continue as:** an already signed-in browser can't hand the app an account the person didn't mean.

## Checked

On 2026-12-25:

- **Server** (`TestDesktopSignsInThroughTheBrowser`):
  - The redirect goes only to `http://127.0.0.1:<port>/auth/callback` with the state.
  - The right verifier gets a `desktop` session that works, once.
  - A wrong verifier gets nothing and uses the code up, and so does an expired code.
  - Someone not signed in, a port below 1024, a state with other characters and a challenge that isn't a SHA-256 are refused.
  - The tests of 0034 still pass.
- **Desktop app** (`TestBrowserSigninComesBackToTheApp`, `TestBrowserSigninCallbackRefusals`, against a fake server):
  - The page opened carries the app's port, a state and a 43-character challenge.
  - The callback trades the code with the matching verifier, saves the session, and works once.
  - Another state reaches nothing. A callback after Cancel is refused. A code the server refuses leaves the app signed out and says why.
- **End to end, locally:** a control plane with the new dashboard inside, and the desktop app's Linux build, both from these branches.
  - The opened address went straight to Google's page. A fake client ID was set, so Google refused it, as expected.
  - Logging in with a password in that tab (standing in for Google) went on to the app's callback by itself: "You're signed in to Meshly". The app was on This laptop at once.
  - With the browser already signed in, the page showed **Continue as Ada Tester** first.
  - Reloading the finished callback was refused.
- **Not checked:** a real Google sign-in. Google's client only allows the live server's address. Also not checked: Meshly.exe opening the browser and coming to the front on Windows, and the Mac app. The Linux build has no browser to open, and showed the address instead.

## What it costs

- **A page served by the app to the browser** (`/auth/callback`), the only one another site may send someone to. It does nothing without the state of the sign-in waiting at that moment.
- **Two small endpoints and a table** (`desktop_codes`, rows that live two minutes).
- **Windows may only flash the app in the taskbar** instead of bringing it to the front, when another app has the focus. The browser tab says to go back to the app either way.
