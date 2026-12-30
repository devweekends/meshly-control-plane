# 0060. The desktop app keeps itself current

Status: Accepted · 2026-12-28 (v0.2.0)

Designed and first built in the earlier repository on 2026-12-26 (numbered 0050 there, never merged), where a build was named by its commit and commit time. Carried into meshly-agent for v0.2.0 and changed to use the release versions of [0056](0056-versions-for-the-agent-cli-and-app.md).

## Problem

A provider got a newer Meshly only by downloading Meshly.zip again and unzipping it over the old one. Nobody does that unprompted, so fixes to the window and to the agent stayed off the laptops that needed them. [0059](0059-choose-what-to-share-and-see-setup-steps.md) makes every start of sharing install the agent that came with the app, and [0057](0057-machines-show-their-agent-version.md) shows owners "Update to v0.1.1" on the dashboard. Both help only once someone downloads a newer app.

## Options

| Option | What happens | Why not, or why |
|---|---|---|
| The agent updates itself from the server | It fetches a newer agent every start or every few hours | The window stays old, and a new agent can meet a window that doesn't understand it. Window fixes still need a download. Linux servers already have this, by hand: `sudo meshly update`. |
| **The app updates itself** | Meshly checks for a newer release, downloads it, checks it and swaps itself in. Its agent comes with it. | Chosen. The window and the agent always match, and one path brings both. It is how Claude Desktop, Docker Desktop, Slack and VS Code keep current. |
| Both | The app updates itself, and the agent too, for laptops whose app is closed for weeks | Two paths to keep correct. The agent of a laptop that shares runs under an open app most of the time anyway. |

Naming a build: the earlier repository compared commit times. A release version is what the rest of Meshly now speaks ([0056](0056-versions-for-the-agent-cli-and-app.md)), what owners see on the dashboard and in Settings, and what the server already knows from its downloads folder's `VERSION` ([0057](0057-machines-show-their-agent-version.md)). Versions compare as numbers: v0.10.0 is newer than v0.2.0.

## Decision

1. **A release says which it is, inside the zip.** meshly-agent's `scripts/package-provider.sh` stamps the release into both desktop apps (`internal/version`) and, for a clean `vX.Y.Z` tag only, writes it to the downloads folder's `VERSION` and to `Meshly/VERSION` inside Meshly.zip.
2. **The server says which is the latest.** `GET /api/v1/desktop/latest?os=windows|mac` (public, as the files are) answers the release, the file (Meshly.zip, or `meshly-desktop-macos` for a Mac), its size and its SHA-256. The hash is worked out once per file and kept while the file is unchanged.
   - The release answered is the one **the zip itself says**, not the folder's `VERSION`. A folder caught halfway through being replaced (new `VERSION`, old zip) never offers an old zip as the new release.
   - The Mac app can't say which release it is without being run, so it is offered only while the folder's `VERSION` and the zip agree, which they do once one release is fully installed.
   - Only an exact release is offered: a zip saying `v0.2.0-3-gabc1234`, `-dirty` or anything else is not, and the answer is 404. So is a zip from before this decision, with no `Meshly/VERSION`.
3. **The app checks 20 seconds after it opens and every 6 hours**, and at once with **Check now** in Settings. A release numerically later than its own is newer. It downloads that release from its own server's address (never one the answer names), checking the size and SHA-256 as it comes. A file that doesn't match is thrown away, and the next check tries again. A checked release waits in `%LOCALAPPDATA%\Meshly\update`, with `staged.json` saying what it is.
4. **Restart to update, or at the next start.** Settings' **Updates** card (which also shows the app's and the agent's versions) and a button in the top bar offer **Restart to update** (not while setup runs). A Meshly that opens with a checked update waiting, newer than itself and still matching its hash, applies it before anything else.
   - **Windows:** every file of the new Meshly.zip is written next to its place as `NAME.new`. Only when all are written does each take its name. The running Meshly.exe moves aside to `Meshly.exe.old`, because Windows lets a running program be renamed but not overwritten. The new Meshly starts, waits for the old one to end, removes `Meshly.exe.old` and opens its window. If anything fails, the old Meshly stays in place and carries on.
   - **Mac:** the program inside Meshly.app is replaced the same way, signed for the Mac ad hoc as `install.sh` does, and the new one starts in the background and opens its page.
5. **The agent follows.** The new Meshly carries its agent, and the next start of sharing installs it (**Update the agent**, 0059). The agent of a laptop that shares rarely stops on its own, so once a run, `updateAgentWhenIdle` compares it with the one this Meshly brings (on a Mac, asks the server whether its agent is newer). If it is older and runs nothing for the community, it is stopped, and Meshly starts it again within 20 seconds with the update. An agent running apps or labs is left until it runs none.
6. **What doesn't update itself.** A development build (no release stamped, or one some commits after a release) says so in Settings and never replaces itself. A Meshly in a folder it can't write in, such as Program Files, says a newer one is out and to download it. A server from before this decision answers 404, and the app says updates aren't offered yet.
7. **The window's update check waits its turn**, like the rest of its refresh since the polling fix: one check at a time, never piling up.

## Why

- A provider shouldn't have to know a new version exists, let alone where the agent lives. Opening Meshly, as they already do, is enough.
- The hash comes from the server over HTTPS, and the file is checked against it before it replaces anything. The download comes only from the address the app was built with or moved to. A tampered or half-downloaded file, or one a cache served stale, is never run.
- Answering what the zip says it is, rather than what the folder says, means the order files are installed in can't make an app download an old Meshly as a new one.
- Writing every file before renaming any, and keeping the old Meshly.exe until the new one has started, means a failed update leaves a Meshly that starts.

## Checked

On 2026-12-28, in meshly-agent and meshly-control-plane:

- `cmd/meshly-desktop` tests: a newer release downloads, is checked and staged, and isn't downloaded twice. A staged file changed on disk is thrown away. The same release, or a newer one here (v0.10.0 against the server's v0.2.0, numbers not text), does nothing. A download that doesn't match its size or hash is never staged, and an answer naming odd files, hashes, sizes or a version that isn't a release is refused before downloading. A server without the endpoint gives "not offered yet". Development builds (`""`, `v0.1.1-3-gabc1234`, `v0.1.1-dirty`) don't update. `go vet` passes for Linux, Windows and the Mac.
- `internal/cp`: `TestDesktopLatest`: the release from the zip's `Meshly/VERSION`; 404 without it and for `0123456789ab 1798000000` (the earlier format), `v0.2.0-3-gabc1234` and `latest`; hashes for both systems; a new release giving the new hash; and, with the folder saying v0.11.0 while the zip is still v0.10.0, Windows offered v0.10.0 and the Mac nothing.
- End to end on this laptop (Windows 11), with this branch's control plane running locally and serving a v0.1.99 Meshly.zip: an "old" v0.1.98 Meshly in its own folder (its own data folder, not signed in) downloaded and staged v0.1.99 in its first check, matching the server's SHA-256. Opened again, it put the new Meshly.exe (byte for byte v0.1.99), README and `VERSION` in place, started the new Meshly and ended, leaving no `Meshly.exe.old` or staged files. The new Meshly checked, found itself current, and downloaded nothing.

Not checked: **Restart to update** pressed in a signed-in window (it runs the same swap), the Mac (built and vetted, not run), a folder Meshly can't write in, and the idle agent restart after a real update.

## What it costs

- Two copies of Meshly.zip on disk for a moment (the download, then the app's own folder), about 30 MB.
- Every running Meshly asks the server four times a day: a small answer, from a hash worked out once per release.
- The first release with this (v0.2.0) still needs one manual download: Meshly v0.1.1 and older have no updater.
- The files aren't signed with a code-signing certificate: the check is the SHA-256 from Meshly's own server over HTTPS. Signing Meshly.exe and the Mac app properly is a later step, and needs a certificate.
