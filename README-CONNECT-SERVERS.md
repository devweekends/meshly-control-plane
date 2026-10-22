# Connect servers to your control plane

This guide connects a server on **another network** (a friend's Ubuntu laptop, or an organization's server anywhere) to the control plane running on **your laptop**. Section 9 is the step-by-step setup; the other sections explain what happens and why.

At the end:

- **Your laptop** runs the control plane (the portal) and the Piko server.
- **The other server** runs only the agent. It joins your organization with one command.
- **Members** deploy Docker images from the portal, and the apps run on that server.

> **About the diagrams:** they are written in Mermaid, inside this file. GitHub draws them as pictures. In VS Code, open this file and press **Ctrl+Shift+V** for the preview; if a diagram shows as plain text there, install the free extension **Markdown Preview Mermaid Support** and open the preview again.
>
> Colors mean the same thing in every diagram: **blue** = control plane, **purple** = Piko, **orange** = Cloudflare, **green** = organization server, **gray** = people.

## Contents

1. [Checklist before you start](#1-checklist-before-you-start)
2. [The big picture](#2-the-big-picture)
3. [Why Cloudflare is needed](#3-why-cloudflare-is-needed)
4. [How Piko works: the Piko pipeline](#4-how-piko-works-the-piko-pipeline)
5. [Cloudflare vs Piko, in depth](#5-cloudflare-vs-piko-in-depth)
6. [Every connection, one by one](#6-every-connection-one-by-one)
7. [Flow: a server joins](#7-flow-a-server-joins)
8. [Flow: a member deploys an app](#8-flow-a-member-deploys-an-app)
9. [Step-by-step setup](#9-step-by-step-setup)
10. [Stop, restart and reboot](#10-stop-restart-and-reboot)
11. [Troubleshooting](#11-troubleshooting)
12. [Limits, and the permanent setup on a cloud server](#12-limits-and-the-permanent-setup-on-a-cloud-server)
13. [Quick reference](#13-quick-reference)

## 1. Checklist before you start

- [ ] **Your laptop:** WSL Ubuntu works, the project is built (`bash scripts/build.sh`), and you can log in to the portal at `http://localhost:8080`.
- [ ] **Your laptop stays awake** during the test. When Windows sleeps, WSL freezes and every server looks lost.
- [ ] **The other server:** Ubuntu or Debian on a 64-bit Intel/AMD processor (x86-64), internet access, and a user who can run `sudo`.
- [ ] **About 20 minutes.**

The other server needs **no open ports and no public address**: everything it does is an outgoing connection.

## 2. The big picture

Read the diagram from left to right: a request starts on the organization server, crosses Cloudflare, and arrives on your laptop.

```mermaid
flowchart LR
    subgraph ORG["ORGANIZATION SERVER"]
        direction TB
        agent["agent<br/>(the service atrium-agent)"]
        pagent["piko agent<br/>(one per running app)"]
        app["your app<br/>(container, 127.0.0.1 only)"]
    end

    subgraph CF["CLOUDFLARE"]
        direction TB
        cpaddr["aaaa-bbbb.trycloudflare.com<br/>(control plane address)"]
        pkaddr["cccc-dddd.trycloudflare.com<br/>(Piko tunnel address)"]
    end

    subgraph LAPTOP["YOUR LAPTOP"]
        direction TB
        cfd["cloudflared"]
        cp["Control plane :8080<br/>portal, organizations,<br/>scheduler, database"]
        piko["Piko server<br/>:8001 tunnels, :8000 visitors"]
    end

    people(["You and members<br/>(browser)"])
    visitors(["Visitors<br/>(browser)"])

    app <-->|"127.0.0.1:41234"| pagent
    agent -->|"sync: outgoing"| cpaddr
    pagent -->|"app tunnel: outgoing"| pkaddr
    cpaddr -->|"down cloudflared's<br/>own connection"| cfd
    pkaddr --> cfd
    cfd -->|"localhost:8080"| cp
    cfd -->|"localhost:8001"| piko
    cp <-->|"the portal"| people
    piko <-->|"port 8000"| visitors

    classDef orgC fill:#e8f5ec,stroke:#2f8a4c,color:#1d2522
    classDef cfC fill:#fdf0e3,stroke:#d9730d,color:#1d2522
    classDef cpC fill:#eaf2fb,stroke:#2f6db5,color:#1d2522
    classDef pikoC fill:#f2ecfc,stroke:#7a4cc9,color:#1d2522
    classDef personC fill:#f1f4f3,stroke:#5b6b66,color:#1d2522
    class agent,app orgC
    class pagent,piko pikoC
    class cpaddr,pkaddr,cfd cfC
    class cp cpC
    class people,visitors personC
    style ORG fill:#f7fbf8,stroke:#2f8a4c,color:#2f8a4c
    style CF fill:#fffaf4,stroke:#d9730d,color:#d9730d
    style LAPTOP fill:#f6f9fd,stroke:#2f6db5,color:#2f6db5
```

| Who | Installs what | Where | How often |
|---|---|---|---|
| You (the platform owner) | Control plane, Piko server, cloudflared | Your laptop: the one central machine | Once |
| Each organization's admin | The agent, with one command copied from the portal | Each of their servers | Once per server |
| Members | Nothing | They only use the portal in a browser | Never |

The programs:

- **Control plane:** the brain. It holds the portal, the accounts and organizations, the database, and the scheduler that decides which server runs each app.
- **Piko server:** the front door for apps. Servers open tunnels to it, and visitors' requests travel down those tunnels (section 4).
- **cloudflared:** gives your laptop public addresses, so servers on other networks can reach it (section 3).
- **Agent:** the hands on each server. It asks the control plane what to run, runs it with Podman, and starts a piko agent for each app.

## 3. Why Cloudflare is needed

Your laptop is behind your home router. A router lets connections **go out**, but drops connections that **come in** from outside:

```mermaid
flowchart LR
    server["Organization server<br/>(another network)"] -->|"tries to connect"| router{{"your home router"}}
    router --x|"dropped: it came in from outside"| laptop["Your laptop<br/>(control plane, Piko)"]

    classDef orgC fill:#e8f5ec,stroke:#2f8a4c,color:#1d2522
    classDef cpC fill:#eaf2fb,stroke:#2f6db5,color:#1d2522
    classDef wallC fill:#e3e7e5,stroke:#5b6b66,color:#1d2522
    class server orgC
    class laptop cpC
    class router wallC
```

**cloudflared** fixes this: both sides call **out** to Cloudflare, and Cloudflare joins the two connections.

```mermaid
flowchart LR
    laptop["Your laptop<br/>(cloudflared)"] -->|"① calls out: allowed"| cf(("Cloudflare<br/>public internet"))
    server["Organization server<br/>(another network)"] -->|"② calls out: allowed"| cf
    cf -.->|"③ passes the server's requests<br/>down the laptop's connection"| laptop

    classDef orgC fill:#e8f5ec,stroke:#2f8a4c,color:#1d2522
    classDef cpC fill:#eaf2fb,stroke:#2f6db5,color:#1d2522
    classDef cfC fill:#fdf0e3,stroke:#d9730d,color:#1d2522
    class server orgC
    class laptop cpC
    class cf cfC
```

- **①** cloudflared on your laptop opens a connection to Cloudflare. It goes out, so your router allows it. Cloudflare gives it a public address, such as `https://aaaa-bbbb.trycloudflare.com`.
- **②** The organization server connects to that address. That also goes out, so its own router allows it.
- **③** Cloudflare passes the server's requests down the connection your laptop opened.

These "quick tunnels" are free and need no Cloudflare account. With a cloud server that has a public address (section 12), you don't need cloudflared at all.

## 4. How Piko works: the Piko pipeline

**Piko** ([github.com/andydunstall/piko](https://github.com/andydunstall/piko)) is the open-source tunnel server at the heart of this project. It lets visitors reach an app that runs on a server nobody can connect to: the server's **piko agent** connects out to the Piko server and keeps that line open, and the Piko server sends visitors' requests down it.

### The parts of Piko in this project

| Part | Where it runs | What it does |
|---|---|---|
| Piko server | Your laptop, started by `scripts/up.sh` | The meeting point: port **8001** takes tunnels from servers, port **8000** takes visitors |
| piko agent | Each organization server, one per running app | Opens and holds that app's tunnel. The agent starts and stops it. |
| Piko ticket | Made by the control plane, sent in every sync reply | Proves which app names a server may serve |
| Shared secret | `/var/lib/fyp/piko-secret` on your laptop | Known only to the control plane and the Piko server: one signs tickets, the other checks them |

### The pipeline

The numbers in the diagram match the list under it.

```mermaid
sequenceDiagram
    autonumber
    box rgb(241,244,243) Anywhere
        participant V as Visitor
    end
    box rgb(234,242,251) Your laptop
        participant PK as Piko server
        participant CP as Control plane
    end
    box rgb(232,245,236) Organization server
        participant AG as Agent + piko agent
        participant APP as Your app (container)
    end

    rect rgb(242,236,252)
        Note over PK,APP: PHASE 1: open the tunnel (once per app)
        CP->>AG: sync reply: run "client" + a Piko ticket (via Cloudflare)
        AG->>APP: podman run: port 3000 on 127.0.0.1:41234 only
        AG->>PK: piko agent opens one WebSocket to :8001, with the ticket (via Cloudflare)
        PK->>PK: checks the ticket, registers "client-testorg" on this WebSocket
    end

    rect rgb(238,244,241)
        Note over V,APP: PHASE 2: serve a request (every visit)
        V->>PK: GET http://client-testorg.localhost:8000/
        PK->>PK: app name = first part of the host name, finds its WebSocket
        PK->>AG: a new stream inside that WebSocket (via Cloudflare)
        AG->>APP: forwards the request to 127.0.0.1:41234
        APP-->>AG: the answer
        AG-->>PK: back up the same stream
        PK-->>V: the page
    end
```

**Phase 1: open the tunnel (once per app)**

1. The control plane's sync reply tells the agent to run the app, and includes a **Piko ticket** that lists the app names this server may serve.
2. The agent starts the container. Its port is published only on `127.0.0.1`, at a free port it picks (41234 here), so nothing outside the server can reach the app directly.
3. The agent starts the app's piko agent:
   ```bash
   piko agent http client-testorg 127.0.0.1:41234 --connect.url https://cccc-dddd.trycloudflare.com --connect.token <the ticket>
   ```
   It opens **one WebSocket** to the Piko server's port 8001. In this laptop setup, that WebSocket travels through Cloudflare (section 5).
4. The Piko server checks the ticket's signature and expiry, and that `client-testorg` is in its list. Then it registers this WebSocket as the way to reach `client-testorg`.

**Phase 2: serve a request (every visit)**

5. A visitor opens `http://client-testorg.localhost:8000/`. Sending the header `x-piko-endpoint: client-testorg` to port 8000 works too.
6. The Piko server takes the app name from the first part of the host name and finds the WebSocket registered for it.
7. It opens a **new stream inside that WebSocket** and sends the request down it.
8. The piko agent hands the request to the container at `127.0.0.1:41234`.
9. The container answers.
10. The answer goes back up the same stream.
11. The Piko server returns it to the visitor.

### The Piko ticket

The control plane signs a fresh ticket in every sync reply (`internal/jwt/jwt.go`). It is a JWT signed with the shared secret (HS256). Decoded, it reads:

```json
{"iat": 1792535311, "exp": 1792621711, "piko": {"endpoints": ["client-testorg"]}}
```

- `iat` and `exp` say when it was issued and when it expires, 24 hours later. Piko checks both.
- `piko.endpoints` lists the only app names this server may serve. A server cannot take over another organization's app, because its ticket does not list that name.
- The agent restarts a tunnel when its ticket has less than an hour left, so tunnels never expire while an app runs.

### One WebSocket, many requests

A piko agent keeps **one** WebSocket open for as long as its app runs. Piko runs many independent streams inside it (this is called multiplexing), so a hundred visitors at the same time still share that one connection, and no new connection to the server is ever needed.

### App names and addresses

- An app's Piko name is `<app>-<org>`, for example `client-testorg`. The portal builds it, so two organizations can both have an app called `client`.
- Its address comes from the control plane setting `FYP_APP_URL`, where `{name}` becomes the app's name. The default is `http://{name}.localhost:8000/`.
- Because Piko reads the name from the first part of the host name, any wildcard address that points at port 8000 works, for example `http://client-testorg.203.0.113.10.nip.io:8000/` on a cloud server.

### Copies, stops and failures

- **Several copies:** when servers run copies of the same app, each copy has its own tunnel under the same name, and Piko spreads requests between them.
- **An app is deleted or moved:** the agent stops that app's piko agent, and Piko forgets the tunnel.
- **A piko agent crashes:** the agent notices within seconds and starts it again.
- **A server goes offline:** its tunnels drop with it, and the control plane moves its apps to another server.

### Security

- Only port **8001** needs a ticket. Port **8000** is open to anyone, because apps are meant to be public.
- Port **8002** (Piko's admin port) only listens on your laptop itself.
- A container is never reachable directly: its port is published on `127.0.0.1` only, so the Piko tunnel is the only way in.

## 5. Cloudflare vs Piko, in depth

Both are **tunnels**: a program behind a router opens an outgoing connection to a public meeting point, and requests come back down that connection. They solve different problems.

```mermaid
flowchart TB
    subgraph CFT["CLOUDFLARE TUNNEL"]
        direction LR
        i1(["servers and people<br/>on the internet"]) --> e1["Cloudflare's network<br/>(trycloudflare.com address)"]
        e1 -->|"down cloudflared's connection"| l1["makes YOUR LAPTOP reachable<br/>localhost:8080 and :8001"]
    end
    subgraph PKT["PIKO TUNNEL"]
        direction LR
        v1(["a visitor"]) --> p1["your Piko server<br/>port 8000"]
        p1 -->|"down the piko agent's WebSocket"| a1["makes EACH APP reachable<br/>on an organization server"]
    end
    i1 ~~~ v1

    classDef cfC fill:#fdf0e3,stroke:#d9730d,color:#1d2522
    classDef cpC fill:#eaf2fb,stroke:#2f6db5,color:#1d2522
    classDef pikoC fill:#f2ecfc,stroke:#7a4cc9,color:#1d2522
    classDef orgC fill:#e8f5ec,stroke:#2f8a4c,color:#1d2522
    classDef personC fill:#f1f4f3,stroke:#5b6b66,color:#1d2522
    class e1 cfC
    class l1 cpC
    class p1 pikoC
    class a1 orgC
    class i1,v1 personC
    style CFT fill:#fffaf4,stroke:#d9730d,color:#d9730d
    style PKT fill:#faf7ff,stroke:#7a4cc9,color:#7a4cc9
```

| Question | Cloudflare quick tunnel | Piko |
|---|---|---|
| Its job in this project | Makes your **laptop's** control plane and Piko server reachable from the internet | Makes **each app** reachable through your Piko server |
| What sits behind it | A port on your laptop: 8080 or 8001 | An app's container on an organization server |
| The program that opens it | `cloudflared`, on your laptop | `piko agent`, on each organization server |
| Who runs the meeting point | Cloudflare, on its own network | You: your Piko server |
| How many | 2, one per port | 1 per running app |
| The address | Random (`https://words.trycloudflare.com`), new every time it starts | You choose it: `<app>-<org>` under `FYP_APP_URL` |
| How a request finds its tunnel | Each address belongs to exactly one tunnel | By name: the first part of the host name, so one Piko server serves many apps |
| Who may open one | Anyone with cloudflared: quick tunnels need no account | Only an agent with a valid ticket signed by your control plane |
| Several copies of one app | Not used here | Piko spreads requests between the copies |
| Cost and reliability | Free, no uptime guarantee: for testing | Free and open source, as reliable as the machine it runs on |
| Needed with a cloud server? | **No** | **Yes:** it is part of the product |

### Tunnel inside a tunnel

In the laptop setup, an app's piko agent connects to `https://cccc-dddd.trycloudflare.com`. Cloudflare passes that to cloudflared on your laptop, which hands it to `localhost:8001`, the Piko server. So **each app's Piko WebSocket travels inside the Cloudflare tunnel**:

```mermaid
flowchart LR
    pa["piko agent<br/>(organization server)"]
    subgraph OUTER["Cloudflare tunnel"]
        subgraph INNER["Piko WebSocket"]
            direction TB
            ra["request A"]
            rb["request B"]
        end
    end
    cfd["cloudflared<br/>(your laptop)"]
    pk["Piko server :8001<br/>(your laptop)"]
    pa --> INNER
    INNER --> cfd
    cfd -->|"localhost:8001"| pk

    classDef orgC fill:#e8f5ec,stroke:#2f8a4c,color:#1d2522
    classDef pikoC fill:#f2ecfc,stroke:#7a4cc9,color:#1d2522
    classDef cfC fill:#fdf0e3,stroke:#d9730d,color:#1d2522
    classDef reqC fill:#ffffff,stroke:#7a4cc9,color:#1d2522
    class pa orgC
    class pk pikoC
    class cfd cfC
    class ra,rb reqC
    style OUTER fill:#fdf0e3,stroke:#d9730d,color:#d9730d
    style INNER fill:#f2ecfc,stroke:#7a4cc9,color:#7a4cc9
```

- The **orange** tunnel exists only because the Piko server is on a laptop behind a router.
- The **purple** WebSocket is Piko's own tunnel. Many requests share it at once.
- Visitors on your laptop do not go through Cloudflare: they reach port 8000 directly.
- On a cloud server, the orange tunnel disappears: the piko agent connects straight to the Piko server's public address.

### Why not use only one of them?

- **Only Cloudflare?** A quick tunnel gives one random address that leads to one port. There would be no app names under one address, no tickets deciding which server may serve which app, and no spreading of requests between copies. That is exactly what Piko adds.
- **Only Piko?** The Piko server is the meeting point, so it needs an address everybody can reach. On a laptop behind a home router it has none. Cloudflare lends it one; a cloud server has one of its own.

## 6. Every connection, one by one

| # | From | To | Address | When | What for |
|---|---|---|---|---|---|
| 1 | Your browser | Control plane | `http://localhost:8080` on your laptop, or the public address | While you use the portal | The portal |
| 2 | The server's installer | Control plane | `https://aaaa-bbbb.trycloudflare.com/install.sh`, `/download/agent`, `/download/piko` | Once, at install | Gets the installer and the two programs |
| 3 | Agent | Control plane | `https://aaaa-bbbb.trycloudflare.com/agent/v1/enroll` | Once, at its first start | Trades the organization key for its own ID and token |
| 4 | Agent | Control plane | `https://aaaa-bbbb.trycloudflare.com/agent/v1/sync` | All the time, at least every 25 seconds | Reports what runs; gets the list of apps to run and a Piko ticket |
| 5 | piko agent (one per app) | Piko server | `https://cccc-dddd.trycloudflare.com` (a WebSocket) | While the app runs | The tunnel that visitors' requests come through |
| 6 | cloudflared | Cloudflare | outgoing, to Cloudflare | While the tunnels run | Keeps your two public addresses connected to your laptop |
| 7 | A visitor | Piko server (port 8000) | `http://NAME-ORG.localhost:8000/` on your laptop | When someone opens the app | Reaches the app |

Connections 2 to 5 start on the server and go out. That is why the server needs no open ports.

## 7. Flow: a server joins

What happens when the server's owner runs the install command:

```mermaid
sequenceDiagram
    autonumber
    box rgb(232,245,236) Organization server
        participant S as Installer, then agent
    end
    box rgb(234,242,251) Your laptop
        participant CP as Control plane
    end
    Note over S,CP: every arrow travels through Cloudflare. The server only calls out.
    S->>CP: GET /install.sh
    CP-->>S: the installer script
    S->>S: installs Podman, from Ubuntu's own servers
    S->>CP: GET /download/agent and /download/piko
    CP-->>S: the two programs, about 46 MB
    S->>S: starts the service atrium-agent
    S->>CP: POST /agent/v1/enroll: organization key, name, CPU, memory
    CP->>CP: the key belongs to your org: save the server, cut it into app slots
    CP-->>S: the server's own ID and token
    loop every few seconds, for as long as the server runs
        S->>CP: POST /agent/v1/sync: what runs here, free CPU and memory
        CP-->>S: the apps to run + a Piko ticket
    end
```

- The **organization key** (`ok_…`) tells the control plane which organization the server belongs to. The server is then cut into app slots of the organization's app size.
- After the first start, the agent uses its **own token**, saved on the server in `/var/lib/atrium-agent/identity.json`. A new organization key does not affect servers that already joined.
- The **sync** is a long-poll: the control plane holds each request for up to 25 seconds and answers at once when there is something new. Every sync also tells the control plane that the server is alive.

## 8. Flow: a member deploys an app

```mermaid
sequenceDiagram
    autonumber
    box rgb(241,244,243) Anywhere
        participant M as Member (browser)
    end
    box rgb(234,242,251) Your laptop
        participant CP as Control plane
        participant PK as Piko server
    end
    box rgb(232,245,236) Organization server
        participant AG as Agent
    end
    Note over AG: its sync is waiting (long-poll)
    M->>CP: Deploy: name, image, port
    CP->>CP: save the app, pick a free slot on an online server
    CP-->>AG: sync reply: run it + a Piko ticket (via Cloudflare)
    AG->>AG: pull the image, run the container on 127.0.0.1
    AG->>PK: piko agent: tunnel for "client-testorg" (via Cloudflare)
    AG->>CP: next sync: running (via Cloudflare)
    CP-->>M: status: running + the app's address
```

1. The member clicks **Deploy** with a name, an image and the port the app listens on inside its container.
2. The control plane saves the app and picks a free app slot on one of the organization's online servers.
3. The agent's waiting sync returns at once with the new list of apps and a Piko ticket.
4. The agent downloads the image (the first time only) and starts the container with its CPU and memory limits.
5. The agent starts the app's piko agent, which opens the tunnel (section 4, phase 1).
6. The next sync reports **running**.
7. The portal shows the status and the address.

## 9. Step-by-step setup

Do the steps in order. Each one says why you do it and what you should see.

> **Which machine?** Steps 0 to 6 and step 8 run on **your laptop**, the central machine that runs the control plane. **Only step 7 runs on the organization server.** Do not install cloudflared on an organization server: it never needs it.

### Step 0: Open a root shell in the project (your laptop)

```powershell
wsl -d Ubuntu -u root --cd /mnt/d/projects/meshly-atrium-mvp
```

**Why:** the control plane, Piko and cloudflared all run inside Ubuntu, as root. All later laptop commands go in this shell.

If you changed any code since the last build, run `bash scripts/build.sh` once.

### Step 1: Install cloudflared (your laptop, first time only)

```bash
curl -fsSL -o /tmp/cloudflared.deb https://github.com/cloudflare/cloudflared/releases/latest/download/cloudflared-linux-amd64.deb
dpkg -i /tmp/cloudflared.deb
cloudflared --version
```

**Why:** cloudflared gives your laptop the public addresses that other networks can reach (section 3). Line 1 downloads it from Cloudflare's official GitHub page, line 2 installs it, line 3 checks it.

**You should see:** `cloudflared version 2026.x.x …`

### Step 2: Stop the control plane (your laptop)

```bash
bash scripts/down.sh
```

**Why:** the control plane reads its public address when it starts, so the tunnels must exist first. This also stops any old tunnels.

**You should see:** `stopped`. Your accounts, organizations and apps stay safe in the database (`/var/lib/fyp/atrium.db`).

### Step 3: Start the two public tunnels (your laptop)

```bash
bash scripts/tunnels.sh start
```

**Why:** one public address for the control plane (port 8080), and one for Piko's tunnel port (8001).

**You should see**, after 10 to 30 seconds, two addresses (yours will have other words):

```text
coordinator: https://aaaa-bbbb.trycloudflare.com
piko:        https://cccc-dddd.trycloudflare.com
```

They are saved in `/var/lib/fyp/public-cp` and `/var/lib/fyp/public-piko`. Show them again any time with `bash scripts/tunnels.sh show`.

### Step 4: Start the control plane with the public addresses (your laptop)

```bash
FYP_PUBLIC_URL=$(cat /var/lib/fyp/public-cp) \
FYP_PIKO_UPSTREAM_URL=$(cat /var/lib/fyp/public-piko) \
HOLD=25s OFFLINE_AFTER=60s LOST_AFTER=5m \
bash scripts/up.sh atrium 0
```

**Why**, part by part:

- `FYP_PUBLIC_URL`: the address the portal puts into the install command and invitation links.
- `FYP_PIKO_UPSTREAM_URL`: where servers open their app tunnels (the piko agent's `--connect.url`).
- `HOLD`, `OFFLINE_AFTER`, `LOST_AFTER`: real-world timings (a sync is held up to 25 s; a silent server is offline after 60 s and its apps move after 5 minutes).
- `atrium 0`: Atrium mode, with no simulated servers on the laptop.

**You should see:** `MVP up in atrium mode with 0 machine(s)`. To double-check the address, run `grep 'portal:' /var/lib/fyp/logs/controlplane.log | tail -1`. It should print your `https://aaaa-bbbb.trycloudflare.com/` address.

### Step 5: Open the portal through its public address (your laptop)

Open your coordinator address from step 3 (`https://aaaa-bbbb.trycloudflare.com`) in your browser and log in.

**Why:** this proves the internet can reach your control plane. A brand-new tunnel can take up to a minute to start working. `http://localhost:8080` keeps working too.

### Step 6: Copy the install command (your laptop)

In the portal, open your organization, then **Servers**, then **Connect a server**, and click **Copy**. The command now starts with your public address:

```text
curl -fsSL https://aaaa-bbbb.trycloudflare.com/install.sh | sudo bash -s -- ok_… SERVER_NAME
```

Send it to the server's owner, for example your friend.

- The `ok_…` part is your **organization key**: it was created together with the organization. Anyone who has it can add servers to your organization, so share it only with people you trust.
- If it leaks, click **Make a new key**. Servers that already joined keep working.

### Step 7: Run the command on the server (the other machine)

On the other machine, open a terminal (on Ubuntu: Ctrl+Alt+T), paste the command, change `SERVER_NAME` at the end to a name such as `friend-laptop`, press Enter, and type the password when `sudo` asks.

To choose how much the server shares, add `CPU` (millicores; 1000 = 1 core) and `MEM` (MB) after `sudo`:

```bash
curl -fsSL https://aaaa-bbbb.trycloudflare.com/install.sh | sudo CPU=4000 MEM=4096 bash -s -- ok_… friend-laptop
```

Without them, the server shares all its CPU and memory except a little kept for its own system.

**You should see:**

```text
[1/4] Container runtime: Podman
podman version …
[2/4] Agent and tunnel programs from https://aaaa-bbbb.trycloudflare.com
[3/4] What this server offers
      4000 millicores and 4096 MB (set CPU= and MEM= to change)
[4/4] Starting the agent as friend-laptop
Done. The agent runs as the service atrium-agent (logs: journalctl -u atrium-agent -f).
This server shows up on your organization's Servers page within a few seconds.
```

**What it did** (section 7 shows it as a diagram):

1. Installed Podman, the program that runs containers, from Ubuntu's own package servers.
2. Downloaded the agent and piko **from your laptop**, through your public address, into `/opt/atrium/`.
3. Created the service `atrium-agent`, which also starts by itself when the server reboots.
4. The agent joined your organization with the key.

### Step 8: Check the server, then deploy an app onto it (your laptop)

In the portal, open **Servers**: `friend-laptop` is **online**, with its app slots. On the server, its owner can watch the agent with `journalctl -u atrium-agent -f`.

New apps go to the first server with a free slot, which is the one that joined first. If your own laptop is also a server (`my-server-1`), pause it so the next app goes to the new server:

```bash
systemctl stop atrium-agent
```

Then, on the **Apps** page, deploy a test app:

| Field | Value |
|---|---|
| App name | `test` |
| Image | `docker.io/traefik/whoami` |
| Port inside the container | `80` |

When the status says **running, on friend-laptop**, open `http://test-ORG.localhost:8000/` on your laptop (`ORG` is your organization's short name, for example `testorg`). The page shows a `Hostname`: that is the container running on your friend's laptop. The request went through the whole Piko pipeline from section 4.

Start your own server again with `systemctl start atrium-agent`.

## 10. Stop, restart and reboot

| You want to | Do this |
|---|---|
| Stop everything on your laptop | `bash scripts/down.sh` (stops the control plane, Piko and the tunnels). Servers keep their apps running, but cannot reach you. |
| Start again later | Steps 0, 2, 3 and 4. |
| After your laptop restarts | Open the root shell (step 0), then steps 2, 3 and 4. |
| Pause a server | On that server: `sudo systemctl stop atrium-agent` (start: `sudo systemctl start atrium-agent`). |
| Remove a server | On that server: `sudo systemctl disable --now atrium-agent`, then `sudo rm -rf /opt/atrium /var/lib/atrium-agent /etc/systemd/system/atrium-agent.service`, then `sudo systemctl daemon-reload`. It shows as offline in the portal. |

**Important: the public addresses change every time the tunnels restart** (step 3 after `down.sh`, or after your laptop restarts). Then every server must run the **new** install command from the Servers page. It keeps its identity and its apps: they start again within a minute.

## 11. Troubleshooting

Logs on your laptop: `/var/lib/fyp/logs/` (`controlplane.log`, `piko.log`, `tunnel-cp.log`, `tunnel-piko.log`). Logs on a server: `journalctl -u atrium-agent -n 50`.

| Problem | Likely cause | Fix |
|---|---|---|
| `curl: (23) … ERROR on write`, then `dpkg`: `archive … is truncated or corrupt` | The download could not be saved: the disk is almost always full | Run `df -h / /tmp`, free some space (for example `apt-get clean`, or `conda clean --all` if you use conda), then run the step again |
| Step 3 says `Cloudflare did not give a public address` | The internet was too slow or blocked when cloudflared asked Cloudflare for an address | Check the connection (open any website), then run `bash scripts/tunnels.sh start` again. The address `https://api.trycloudflare.com` is never yours: it is Cloudflare's own service. |
| The install command still says `localhost` | The control plane started without the public addresses | Do steps 2, 3 and 4 again |
| `up.sh` says "already running" | The control plane is still running, or your laptop restarted | Run `bash scripts/down.sh` first |
| On the server: `Could not resolve host` | The address is old (the tunnels restarted) or mistyped | Copy the command again from the Servers page |
| On the server: `enrollment key is unknown, used up or expired` | Someone clicked **Make a new key** | Copy the current command from the Servers page |
| On the server: `supports x86-64 (amd64) Linux servers only` | The machine has an ARM processor | Use a 64-bit Intel/AMD machine |
| The server shows offline | Its agent stopped, it lost internet, your laptop went to sleep, or the addresses changed | On the server: `systemctl status atrium-agent` and the log above. Keep your laptop awake. After address changes, run the new install command. |
| An app stays "waiting" | No free app slot on an online server | Delete an app, or connect another server |
| An app shows "failed" | Wrong image name, a private image, or the program crashed | Read the reason under the status, then check the image name and port |
| An app opens on your laptop but not on other devices | In this setup app addresses only work on your laptop | Use the permanent setup (section 12) |

## 12. Limits, and the permanent setup on a cloud server

This laptop setup is for testing:

- Your laptop must stay on and awake.
- The public addresses change when the tunnels restart, and every server must then run the new install command.
- App addresses work only on your laptop.
- Cloudflare's quick tunnels have no uptime guarantee.

For real organizations, move the control plane and Piko to a **cloud server with a public IP address** (any provider, Ubuntu on x86-64). Then nobody needs cloudflared, the addresses never change, and app addresses work for everyone:

```mermaid
flowchart TB
    people(["You, members and visitors<br/>(any network)"])
    subgraph VM["CLOUD SERVER (public IP)"]
        direction LR
        vcp["Control plane :8080"]
        vpk["Piko server :8000 and :8001"]
    end
    sa["Organization server A<br/>(anywhere, behind any router)"]
    sb["Organization server B<br/>(anywhere, behind any router)"]
    sc["Organization server C<br/>(anywhere, behind any router)"]
    people --> VM
    sa -->|"outgoing"| VM
    sb -->|"outgoing"| VM
    sc -->|"outgoing"| VM

    classDef orgC fill:#e8f5ec,stroke:#2f8a4c,color:#1d2522
    classDef cpC fill:#eaf2fb,stroke:#2f6db5,color:#1d2522
    classDef pikoC fill:#f2ecfc,stroke:#7a4cc9,color:#1d2522
    classDef personC fill:#f1f4f3,stroke:#5b6b66,color:#1d2522
    class sa,sb,sc orgC
    class vcp cpC
    class vpk pikoC
    class people personC
    style VM fill:#f6f9fd,stroke:#2f6db5,color:#2f6db5
```

In short:

1. Create the cloud server and allow incoming TCP ports **22, 8080, 8001 and 8000** in the provider's firewall.
2. From your laptop's root shell (in the project folder), copy the programs and scripts. Replace `VM_IP` with the server's public address:
   ```bash
   scp /opt/fyp/bin/{controlplane,agent,fyp} /usr/local/bin/piko scripts/up.sh scripts/down.sh root@VM_IP:/root/
   ```
3. On the cloud server:
   ```bash
   mkdir -p /opt/fyp/bin /root/scripts && mv /root/{controlplane,agent,fyp} /opt/fyp/bin/ && mv /root/piko /usr/local/bin/ && mv /root/{up,down}.sh /root/scripts/
   ln -sf /opt/fyp/bin/fyp /usr/local/bin/fyp
   FYP_PUBLIC_URL=http://VM_IP:8080 FYP_PIKO_UPSTREAM_URL=http://VM_IP:8001 FYP_APP_URL='http://{name}.VM_IP.nip.io:8000/' HOLD=25s OFFLINE_AFTER=60s LOST_AFTER=5m bash /root/scripts/up.sh atrium 0
   ```
4. Open `http://VM_IP:8080`, sign up and create your organization (it is a new, empty database), then connect servers from its Servers page, exactly as in steps 6 and 7.

`{name}.VM_IP.nip.io` gives every app its own address without buying a domain, for example `http://client-testorg.203.0.113.10.nip.io:8000/`. Before real customers use it, put a domain with HTTPS in front, so passwords never travel in plain text.

## 13. Quick reference

**Ports on the central machine**

| Port | Program | Who connects |
|---|---|---|
| 8080 | Control plane and portal | Browsers, installers, agents |
| 8001 | Piko server, tunnel side | The piko agent of each running app |
| 8000 | Piko server, visitor side | Visitors opening apps |
| 8002 | Piko server, admin | Only programs on the same machine |

**Files on your laptop**

| Path | What it is |
|---|---|
| `/opt/fyp/bin/` | The built programs: `controlplane`, `agent`, `fyp` |
| `/var/lib/fyp/atrium.db` | The database: accounts, organizations, servers, apps |
| `/var/lib/fyp/piko-secret` | The secret shared by the control plane and the Piko server |
| `/var/lib/fyp/public-cp`, `/var/lib/fyp/public-piko` | The current public addresses |
| `/var/lib/fyp/logs/` | Logs of the control plane, Piko and the tunnels |

**Files on a server**

| Path | What it is |
|---|---|
| `/opt/atrium/agent`, `/opt/atrium/piko` | The two programs, downloaded from your control plane |
| `/var/lib/atrium-agent/identity.json` | The server's own ID and token |
| `/etc/systemd/system/atrium-agent.service` | The service that keeps the agent running |

**Commands, in setup order**

```bash
# your laptop (root shell in the project folder)
bash scripts/down.sh
bash scripts/tunnels.sh start
FYP_PUBLIC_URL=$(cat /var/lib/fyp/public-cp) FYP_PIKO_UPSTREAM_URL=$(cat /var/lib/fyp/public-piko) HOLD=25s OFFLINE_AFTER=60s LOST_AFTER=5m bash scripts/up.sh atrium 0

# the other server: the command copied from the portal, with a name for the server
curl -fsSL https://aaaa-bbbb.trycloudflare.com/install.sh | sudo bash -s -- ok_… friend-laptop
```
