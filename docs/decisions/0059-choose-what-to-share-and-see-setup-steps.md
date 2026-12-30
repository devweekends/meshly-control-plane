# 0059. Choose what to share first, and see setup's steps as they go

Status: Accepted · 2026-12-26 · ported to meshly-agent 2026-12-28 (v0.2.0)

Built in the earlier repository (`feat/sharing-setup-flow`, never merged there, numbered 0049 then) and carried into meshly-agent for v0.2.0, merged by hand with what devweekends added since: the labs disk control (PR 8) and the status polling that waits for each answer ([0056](0056-versions-for-the-agent-cli-and-app.md)).

## Problem

Sharing a laptop in the desktop app was one button with no feedback.

- **Share this laptop** (and **Start sharing** after a restart) showed a spinner and "takes a minute or two". Nothing said what was happening, how far it had got, or when it would be done. A failure showed only "Setup failed" and a log.
- **The size of the share was fixed before the person could choose it.** Every new laptop shared the agent's built-in default, 2 cores and 2 GB. **What you share** appeared only once sharing ran, so changing it meant sharing first.
- **After Windows restarted, or stopped Ubuntu, sharing stayed off** until the person opened Meshly and pressed **Start sharing**.

The team found this on 2026-12-25, while testing the latest Meshly.exe.

## How others do it

Researched on 2026-12-25:

- **Folding@home** asks for a level (Light, Medium, Full) on a slider, with half the CPU threads for Light, and starts laptops low.
- **BOINC** asks for a share of CPUs and memory, with different limits while the computer is in use and while it is idle.
- **Golem** asks for cores, memory and disk when a provider sets up.
- **Docker Desktop** gives its Linux VM half the memory by default, with sliders to change it.
- **Salad** has you turn CPU and GPU on, says it is preparing the machine, then shows "Finding Job" until work comes.
- **Nielsen Norman Group** and **Microsoft's Windows guidelines** say a wait longer than about 10 seconds needs the steps or the time left, not a spinner; one indicator for the whole process; and a setup wizard of three steps or fewer.

## Decision

1. **Choose before installing.** **Share this laptop** shows presets worked out from the most the agent would offer: 90% of the cores, and the memory less what is always kept free for the owner (512 MB or a tenth), each in quarter steps. Apps come in units of ¼ core and ¼ GB together (small 1, medium 2, large 4), so cores without memory to go with them earn nothing, and the other way round: **each preset shares as many cores as GB.** With *most* the smaller of the two maxima:
   - **Light:** a quarter of *most*, at least 1 core and 1 GB where *most* allows.
   - **Balanced** (the default): half of *most*, never less than Light.
   - **More:** all of *most*.
   - **Custom:** sliders, in quarter cores and quarter GB, whose ends are the quarter-step maxima, so they can be reached.

   Each tile says what it shares and what it can earn at most (1 credit a minute per unit in use). Under the tiles, or under the sliders in **What you share**, the window says what stays free for the owner and what the choice earns. A choice too small for a large app (under 1 core and 1 GB) says how many small apps fit, and that the laptop would get few. One with more cores than GB, or more GB than cores, says how much of it apps can use. The first presets matched neither: on a laptop with 12 cores and Ubuntu allowed 3.8 GB they offered 3 cores and 1 GB (Light), 6 cores and 1 GB (Balanced) and 10 cores and 1.75 GB, where 6 cores and 1 GB earns no more than 1 core and 1 GB. The window also says how much of the computer the Linux can use. The button names the choice ("Share 1.5 cores and 1.5 GB"). Signing in no longer starts the install by itself: it opens on this choice.
2. **The same choice to change it.** **What you share** has the same tiles above its sliders, and the sharing card has a **Change** button that opens it.
3. **The installer takes the choice.** `install-agent.sh` writes `CPU` and `MEM` into `agent.env`, so the agent starts with them. Then the app gives them to the running agent (`POST /local/limits`), which keeps them in `owner.json` over the flags. A reinstall without a choice (Edorax's **Set up this Mac again**) keeps the owner's earlier one.
4. **A checklist with an overall bar.** Every run (install or start) writes a plan and marker lines to the setup log: `::plan install-windows <ms>`, `::step podman start <ms>`, `::step podman done <ms>`, `::step podman fail <ms> <why>`. The app writes the steps it runs itself. `install-agent.sh` writes its own, and its `ERR` trap marks the step it fails in. `progress.go` reads the last plan into steps (waiting, active, done, skipped or failed, with times), and a bar weighted by how long each step usually takes. A running step counts for the time it has had, never all of its share. The window shows the steps, seconds per step, roughly how long is left, a hint under slow steps ("Usually 1 to 3 minutes the first time"), and the failed step in plain words with **Try again**. The log, without the marker lines, is under **Details**.

   | Plan | Steps |
   |---|---|
   | install, Windows | Check Ubuntu, Link to your account, Install Podman, Install the agent, Start the agent, Connect to Meshly, Ready for apps |
   | install, Mac | Link to your account, Get Lima and the VM, Start the VM, Download the agent, Install Podman, Install the agent, Start the agent, Connect, Ready |
   | start, Windows | Start Ubuntu, Update the agent, Start the agent, Connect, Ready |
   | start, Mac | Start the VM, Update the agent, Start the agent, Connect, Ready |
5. **The last two steps are checked, not run.** **Connect to Meshly** is done when the agent has synced with the server since the run began. **Ready for apps** is done when the server lists this machine as `usable` or `used` (`GET /api/v1/capacity?mine=1`). They fail after 2 and 3 minutes, with the agent's last error or the server's status. The status route checks them while a run is open and the window is showing it, and writes the result to the log, so it holds.
6. **Sharing says how much, and whether work has come.** The card reads "Sharing 2 cores and 2 GB", then "Waiting for the first app", or how many apps run here; its first figure is what that can earn an hour, not the amount again. The table of what runs here moved off **This laptop** into its own tab, **Running here**, with a count beside it in the sidebar while anything runs; the card's **Apps here** number links to it. This laptop is about the laptop's state and the owner's choices, and the table was empty most of the time (paused, waiting, labs on), a large box at the end of a long page. The tab is where a history of what ran here and what it earned would go.
7. **Meshly starts sharing again by itself** on a computer that shares, when the agent has stopped. `autoStartLoop` looks every 20 seconds while someone is signed in, starts it with the same steps as **Start sharing**, and after a failed start waits 1, 2, 5, then 15 minutes. A computer shares once the app installed the agent there (the `agent-installed` mark next to the setup log). For a Windows laptop set up by a Meshly from before the mark, the app looks for `/opt/meshly/agent` once per run, since looking starts Ubuntu. **Start sharing** stays, as "Sharing has stopped", for the moments in between.
8. **Asking what's set up never starts Ubuntu.** The status route counts a laptop as installed by the app's mark, and asks Ubuntu only when there is none; it reads Ubuntu's size only before setup, for the choice. The page opens on "Checking this laptop…" with a spinner, never a blank page. It asks Meshly's server and the laptop at the same time, not one after the other, and the app gives up on an agent that doesn't answer after 3 seconds instead of the default 30. The first build asked Ubuntu at every refresh: right after Meshly opened on a laptop whose Ubuntu had stopped, the page stayed blank for seconds while Windows booted it, and the refreshes kept starting it.
9. **A Windows start uses this Meshly's addresses**, as a Mac's start already did: it rewrites `CP` and `PIKO` in `agent.env` before starting. A laptop set up while Meshly was at `meshly.vendorzone.tech` moves to `meshlycloud.com` at its next start ([0048](0048-desktop-app-addresses-are-built-in.md)).
10. **Every start updates the agent to the one this Meshly brings.** Before, a start ran whatever agent was installed, and only setting the laptop up again from nothing replaced it: a provider who downloaded a new Meshly kept the old agent, and every agent fix stayed off their laptop. Now each start runs `refresh-agent.sh` first, as the step **Update the agent**. It compares the installed agent with the one next to Meshly.exe (on a Mac, the server's, downloaded only when it is newer than the installed one, with `curl -z`), and when they differ it stops the agent and installs the new one, the scripts and the lab tools (`install-labs.sh`, split out of `install-agent.sh` so both use it). The laptop's identity, what it runs, `agent.env` and `owner.json` stay, so it doesn't join again. When nothing differs the step is skipped; when the update fails, the installed agent starts anyway.
11. **The Edorax labs card is one row.** Labs are an option most providers won't use. The card shows its title, one line and **Share with Edorax**, with the five points behind **How labs work**. When the laptop can't run labs, the button goes and the line says "Not available on this laptop" with **Why?**, which opens the reason in a plain note, not a yellow warning. Only what the owner can act on shows open: setting a Mac up again, labs that wait, a laptop sharing labs that can't run them now. The agent gives the reason that matters first: no `/dev/kvm` before missing lab tools, since the tools wouldn't help without it; for missing tools it says the app installs them at its next start.
12. **Amounts read the same everywhere.** Memory is always in GB and cores always say "cores", with at most two decimals and no trailing zeros. What people choose comes in quarters and keeps them (0.25 GB, 1.75 GB); readings show one decimal (7.4 GB, 1.2 GB). Before, the chosen amount showed as "0.25 GB" on the slider and "0.3 GB" on the card, the slider's end as "3.03 GB" and the line under it as "3.0 GB", Meshly's memory as "0 MB" beside a graph in GB, and the CPU slider ended at 10.8 cores it couldn't reach in quarter steps. Graphs keep the digits of small values, and a graph of cores is never shorter than 1 core, so an almost idle machine's axis no longer reads 0, 0, 0. **What you share** lays its tiles out two by two, so Custom isn't alone on a row. On **Earnings**, the time of all machines added up reads "Time in the pool, N machines added up", not as one machine's time.

## Why

- A share the owner chose is one they trust, and the laptop's owner is the one who knows how much they can spare. The presets keep that a single click, and Balanced matches what similar apps start with.
- Steps with times turn "is it stuck?" into "Podman is installing, about 2 minutes left". A failure names the step, so the person and whoever helps them know where to look.
- The marker lines keep progress in the one place every run already writes to, the setup log. A window opened halfway through a run, or after it, sees the same thing.
- Starting again by itself is what "Closing Meshly doesn't stop sharing" promised. Before, the promise held only until Windows stopped Ubuntu.
- Updating at every start is how desktop apps keep their background parts current: opening the new version is the update. A provider shouldn't have to know there is an agent inside Ubuntu, let alone reinstall it.

## Checked

On 2026-12-26:

- `cmd/meshly-desktop` tests: `TestSetupProgressFromTheLog` (steps, times, the bar, a failure's reason from the marker or the log, a finished run, only the last plan counting), `TestTheLogShownHasNoMarkers`, `TestMachineForTheChoice`. All the desktop app's tests pass; `go vet` passes for Linux, Windows and the Mac.
- On this laptop (Windows 11, WSL Ubuntu, agent installed but stopped), the new Meshly.exe started sharing by itself within seconds of opening: Ubuntu, the agent, connected, and ready, in about 7 seconds. The sharing card read "Sharing 2 cores and 2.0 GB · Waiting for the first app".
- After `wsl --shutdown`, a newly opened Meshly showed "Sharing has stopped" within 3 seconds, then the start's checklist, and was sharing again after about 30 seconds. The agent's `agent.env` moved from `meshly.vendorzone.tech` to `meshlycloud.com`.
- The window's page, with made-up setup data in a browser: the chooser (presets for 12 cores and 7.5 GB; Custom; the choice kept across refreshes and sent with the install), the checklist while Podman installs, a failed step with **Try again** sending the same choice, "Sharing has stopped", the finished checklist hiding 8 seconds after its last step, and **Change** in **What you share**.

- The agent update, on this laptop: the November agent (`/opt/meshly/agent` from 2026-11-18) was stopped with Ubuntu, and the new Meshly.exe replaced it with the agent next to it in its first start: **Update the agent** done in half a second, then started, connected and ready. `identity.json` was unchanged (same machine, `m-d450cb52`), and the new agent reported why labs can't run here, where the old one said nothing. The November agent kept the owner's share only in memory, so this laptop came back at the default 2 cores and 2 GB; agents since keep it in `owner.json`, which the update leaves alone.
- `internal/agent` tests pass, with `TestLocalLabsChoice` accepting either reason (a machine without KVM now gets that one).
- Point 12 and the matched presets, on this laptop (Ubuntu may share at most 10.8 cores and 3.03 GB, sharing 0.25 cores and 0.25 GB): the card reads "Sharing 0.25 cores and 0.25 GB" and "Earns up to 60/h"; the tiles offer 1 core · 1 GB, 1.5 cores · 1.5 GB and 3 cores · 3 GB, two by two with Custom; the sliders end at 10.75 cores and 3 GB, as the line under them says; the hint says only one small app fits; graphs and Right now read 5.9 GB, 1.4 GB of 7.4 GB and 1 GB kept free. The formatters, presets and hints were also run on sample values (256 MB to 20 GB, 0.25 to 12 cores, a 7.2-core 14 GB machine, out-of-step choices).

On 2026-12-28, in meshly-agent: the desktop and agent tests pass, `go vet` passes for Linux, Windows and the Mac, the install scripts parse (`bash -n`), and the window's script parses.

Not checked: a first install from nothing on Windows (this laptop already had the agent), the Mac (built and vetted, not run), and the 2- and 3-minute failures of the checked steps.

## What it costs

- The step lists and their usual times live in `progress.go` and the page. A new step in `install-agent.sh` needs a line in both, or the window doesn't show it.
- Every 20 seconds, a signed-in Meshly asks whether the agent answers, a local HTTP call. On Windows it runs `wsl.exe` only when the agent doesn't answer.
- A start on Windows compares two 10 MB files (`cmp`), well under a second. A Mac start asks the server whether its agent is newer: "not modified" until a release.
- The checked steps call the server's capacity list every 2 seconds while a run's window is open, for up to 3 minutes.
