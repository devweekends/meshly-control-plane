# The first real gateway: Ubuntu's AppArmor stopped wg, and the installer failed in /home

2026-12-15 · Status: Fixed (gateway and agent write wg's files under `/etc/wireguard/meshly`; the install command saves to `/tmp`)

## What happened

The first gateway was set up on an AWS t3.micro running Ubuntu. Three things went wrong:

1. **The install command failed** with `curl: (23) client returned ERROR on write`. It was run from `/home`, where the `ubuntu` user can't write, and the command saved the installer in the current folder.
2. **The gateway started but carried no tunnels.** Its card in **Admin → Gateways** said:

   ```
   its WireGuard peers: wg syncconf mgw0 /var/lib/meshly-gateway/wg.conf: exit status 1: fopen: Permission denied
   ```

3. **Visits to a VPS's public address didn't arrive** until the security group let in all TCP, UDP and ICMP. Only UDP 51820 was open, as the docs said.

## Why

- **AppArmor:** Ubuntu ships a profile for `/usr/bin/wg` (`/etc/apparmor.d/wg`). It lets `wg` read and write files only under `/etc/wireguard`. The gateway wrote `wg.conf` in `/var/lib/meshly-gateway`, so `wg` couldn't open it, even as root. The agent hands `wg` each VPS's tunnel key the same way, from `/var/lib/meshly-*`, so a provider's Linux server on Ubuntu would hit it too. WSL doesn't turn AppArmor on, so laptops and the tests never saw it.
- **The public address:** AWS's security group checks every packet before it reaches the gateway. The docs listed only the tunnels' port.
- **AWS limits** came up next: a t3.micro can hold one extra private IP, so it can give only one VPS an address, and a region starts with 5 Elastic IPs.

## Fix

- The gateway writes `wg.conf` in `/etc/wireguard/meshly` (`-wg-dir`). The installer makes that folder and removes the old `wg.conf`, which held the gateway's key a second time.
- The agent copies a VPS's key into `/etc/wireguard/meshly` just for `wg set`, and removes the copy straight after.
- The install command saves to `/tmp/install-gateway.sh`, so it works from any folder.
- `operations.md` and the gateway page say which ports to open for public addresses, and give AWS's limits.

Until a gateway is updated, this rule lets `wg` read the old place: `echo '/var/lib/meshly-gateway/** r,' | sudo tee /etc/apparmor.d/local/wg && sudo apparmor_parser -r /etc/apparmor.d/wg`.

## Lesson

A program can be blocked by a rule that isn't on the test machine. Ubuntu confines some ordinary tools (`wg` among them). Put files a confined tool reads where its profile allows, and try a new server program once on a stock cloud image before people depend on it.
