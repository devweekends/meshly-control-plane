package cp

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"
)

// Database: PostgreSQL, the single source of truth behind every module. One
// schema serves the community cloud and every organization: org_id is empty
// (NULL) for the community and set for an organization. Metrics and the log
// history live elsewhere (metrics.go, logs.go), so streams of readings and log
// lines never slow down scheduling.
//
// Times are milliseconds since the epoch (BIGINT); credits are millicredits.
// A secret's value is sealed (secrets.go): the database never holds it in clear.
const schema = `
CREATE TABLE IF NOT EXISTS orgs(
  id TEXT PRIMARY KEY, name TEXT NOT NULL UNIQUE, invite_code TEXT NOT NULL UNIQUE,
  created_at BIGINT NOT NULL);
CREATE TABLE IF NOT EXISTS users(
  id TEXT PRIMARY KEY, email TEXT NOT NULL UNIQUE, name TEXT NOT NULL, pass_hash TEXT NOT NULL,
  role TEXT NOT NULL DEFAULT 'consumer', org_id TEXT REFERENCES orgs(id), org_role TEXT NOT NULL DEFAULT '',
  is_admin BOOLEAN NOT NULL DEFAULT FALSE, created_at BIGINT NOT NULL);
CREATE TABLE IF NOT EXISTS sessions(
  token_hash TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  client TEXT NOT NULL DEFAULT 'web', expires_at BIGINT NOT NULL);
-- A person's GitHub tokens, sealed (githubapp.go). What they may read is asked of GitHub each time.
CREATE TABLE IF NOT EXISTS github_connections(
  user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE, github_id BIGINT NOT NULL, login TEXT NOT NULL,
  token TEXT NOT NULL, refresh TEXT NOT NULL DEFAULT '', token_expires BIGINT NOT NULL DEFAULT 0,
  refresh_expires BIGINT NOT NULL DEFAULT 0, created_at BIGINT NOT NULL);
CREATE INDEX IF NOT EXISTS github_connections_github ON github_connections(github_id);
CREATE TABLE IF NOT EXISTS capacity(
  id TEXT PRIMARY KEY, name TEXT NOT NULL, owner_id TEXT NOT NULL, org_id TEXT REFERENCES orgs(id),
  machine_id TEXT, cpu_milli INTEGER NOT NULL, mem_mb INTEGER NOT NULL,
  created_at BIGINT NOT NULL, withdrawn_at BIGINT NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS keys(
  key TEXT PRIMARY KEY, uses_left INTEGER NOT NULL, expires_at BIGINT NOT NULL,
  owner_id TEXT NOT NULL DEFAULT '', org_id TEXT, capacity_id TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS machines(
  id TEXT PRIMARY KEY, name TEXT NOT NULL, token_hash TEXT NOT NULL,
  owner_id TEXT NOT NULL DEFAULT '', org_id TEXT REFERENCES orgs(id),
  os TEXT NOT NULL DEFAULT '', public_ip TEXT NOT NULL DEFAULT '',
  cpu_milli INTEGER NOT NULL, mem_mb INTEGER NOT NULL,
  hw_cpu_milli INTEGER NOT NULL DEFAULT 0, hw_mem_mb INTEGER NOT NULL DEFAULT 0,
  host_free_cpu INTEGER NOT NULL DEFAULT 0, host_free_mem INTEGER NOT NULL DEFAULT 0,
  host_busy_pct DOUBLE PRECISION NOT NULL DEFAULT 0, host_mem_total INTEGER NOT NULL DEFAULT 0, host_mem_avail INTEGER NOT NULL DEFAULT 0,
  dev_busy_pct DOUBLE PRECISION NOT NULL DEFAULT 0, dev_mem_total INTEGER NOT NULL DEFAULT 0, dev_mem_avail INTEGER NOT NULL DEFAULT 0,
  status TEXT NOT NULL, runtime_error TEXT NOT NULL DEFAULT '',
  last_seen BIGINT NOT NULL, synced_at BIGINT NOT NULL DEFAULT 0, version BIGINT NOT NULL DEFAULT 0,
  created_at BIGINT NOT NULL, online_since BIGINT NOT NULL DEFAULT 0, pool_ms BIGINT NOT NULL DEFAULT 0);
-- role: '' runs apps; 'builder' turns apps' source into images and runs no apps.
ALTER TABLE machines ADD COLUMN IF NOT EXISTS role TEXT NOT NULL DEFAULT '';
-- A builder's promise (Admin > Builders) carries its role, so the machine that
-- joins with its key is a builder from the start, and stays one when it joins again.
ALTER TABLE capacity ADD COLUMN IF NOT EXISTS role TEXT NOT NULL DEFAULT '';
CREATE TABLE IF NOT EXISTS workloads(
  id TEXT PRIMARY KEY, name TEXT NOT NULL UNIQUE, kind TEXT NOT NULL, image TEXT NOT NULL,
  port INTEGER NOT NULL, cmd TEXT NOT NULL, env TEXT NOT NULL DEFAULT '{}',
  cpu_milli INTEGER NOT NULL, mem_mb INTEGER NOT NULL, units INTEGER NOT NULL DEFAULT 1, size TEXT NOT NULL DEFAULT '',
  mode TEXT NOT NULL DEFAULT 'spot', replicas INTEGER NOT NULL, retries INTEGER NOT NULL,
  owner TEXT NOT NULL, created_by TEXT NOT NULL DEFAULT '', org_id TEXT REFERENCES orgs(id),
  lease_until BIGINT NOT NULL DEFAULT 0, logs_until BIGINT NOT NULL DEFAULT 0,
  state TEXT NOT NULL, created_at BIGINT NOT NULL);
CREATE TABLE IF NOT EXISTS secrets(
  id TEXT PRIMARY KEY, workload_id TEXT NOT NULL, name TEXT NOT NULL,
  host TEXT NOT NULL DEFAULT '', url_env TEXT NOT NULL DEFAULT '', url_path TEXT NOT NULL DEFAULT '',
  value TEXT NOT NULL, uses BIGINT NOT NULL DEFAULT 0, last_used BIGINT NOT NULL DEFAULT 0,
  created_at BIGINT NOT NULL, UNIQUE(workload_id, name));
CREATE TABLE IF NOT EXISTS instances(
  id TEXT PRIMARY KEY, workload_id TEXT NOT NULL, machine_id TEXT NOT NULL,
  role TEXT NOT NULL DEFAULT 'primary', attempt INTEGER NOT NULL, state TEXT NOT NULL, exit_code INTEGER,
  output TEXT NOT NULL DEFAULT '', error TEXT NOT NULL DEFAULT '', tunnel BOOLEAN NOT NULL DEFAULT FALSE,
  created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL,
  started_at BIGINT NOT NULL DEFAULT 0, ended_at BIGINT NOT NULL DEFAULT 0);
-- log_at: the newest log line received from the copy (Unix ns); databases made before it get it here.
ALTER TABLE instances ADD COLUMN IF NOT EXISTS log_at BIGINT NOT NULL DEFAULT 0;
CREATE INDEX IF NOT EXISTS instances_machine ON instances(machine_id, state);
CREATE INDEX IF NOT EXISTS instances_workload ON instances(workload_id, state);
CREATE TABLE IF NOT EXISTS leases(
  id TEXT PRIMARY KEY, instance_id TEXT NOT NULL, workload_id TEXT NOT NULL, machine_id TEXT NOT NULL,
  consumer_id TEXT NOT NULL, provider_id TEXT NOT NULL, org_id TEXT, units INTEGER NOT NULL, role TEXT NOT NULL,
  start_at BIGINT NOT NULL, end_at BIGINT NOT NULL DEFAULT 0, billed_until BIGINT NOT NULL);
CREATE INDEX IF NOT EXISTS leases_open ON leases(end_at, billed_until);
-- builds: an app's source turned into an image on a builder machine. status is
-- queued, building, done or failed; token_hash is the build's one-time
-- registry token (made from salt, builds.go), good only while it is building
-- (imagegate.go).
CREATE TABLE IF NOT EXISTS builds(
  id TEXT PRIMARY KEY, workload_id TEXT NOT NULL, repo TEXT NOT NULL, branch TEXT NOT NULL DEFAULT '',
  commit_sha TEXT NOT NULL DEFAULT '', folder TEXT NOT NULL DEFAULT '',
  build_cmd TEXT NOT NULL DEFAULT '', start_cmd TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL, salt TEXT NOT NULL DEFAULT '', token_hash TEXT NOT NULL DEFAULT '', machine_id TEXT NOT NULL DEFAULT '',
  digest TEXT NOT NULL DEFAULT '', size_mb INTEGER NOT NULL DEFAULT 0, error TEXT NOT NULL DEFAULT '',
  output TEXT NOT NULL DEFAULT '', log_at BIGINT NOT NULL DEFAULT 0, created_by TEXT NOT NULL DEFAULT '',
  created_at BIGINT NOT NULL, started_at BIGINT NOT NULL DEFAULT 0, finished_at BIGINT NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS builds_workload ON builds(workload_id, created_at);
CREATE INDEX IF NOT EXISTS builds_status ON builds(status, machine_id);
CREATE TABLE IF NOT EXISTS credit_ledger(
  id BIGSERIAL PRIMARY KEY, user_id TEXT NOT NULL, lease_id TEXT NOT NULL DEFAULT '',
  delta_mc BIGINT NOT NULL, reason TEXT NOT NULL, at BIGINT NOT NULL);
CREATE INDEX IF NOT EXISTS credit_user ON credit_ledger(user_id, at);
CREATE TABLE IF NOT EXISTS failovers(
  id BIGSERIAL PRIMARY KEY, workload_id TEXT NOT NULL, from_instance TEXT NOT NULL UNIQUE, from_machine TEXT NOT NULL,
  to_instance TEXT NOT NULL DEFAULT '', to_machine TEXT NOT NULL DEFAULT '', how TEXT NOT NULL DEFAULT '',
  reason TEXT NOT NULL, down_at BIGINT NOT NULL, detected_at BIGINT NOT NULL, serving_at BIGINT NOT NULL DEFAULT 0);
-- device_logins: a terminal waiting for a person to allow it in the browser
-- (device.go): only the device code's hash is kept; result holds what the
-- terminal gets once allowed, and the row goes when it takes it or expires.
CREATE TABLE IF NOT EXISTS device_logins(
  device_hash TEXT PRIMARY KEY, user_code TEXT NOT NULL UNIQUE, purpose TEXT NOT NULL,
  name TEXT NOT NULL DEFAULT '', cpu_milli INTEGER NOT NULL DEFAULT 0, mem_mb INTEGER NOT NULL DEFAULT 0,
  os TEXT NOT NULL DEFAULT '', ip TEXT NOT NULL DEFAULT '', state TEXT NOT NULL DEFAULT 'pending',
  result TEXT NOT NULL DEFAULT '', user_id TEXT NOT NULL DEFAULT '',
  created_at BIGINT NOT NULL, expires_at BIGINT NOT NULL);
-- The open failovers of an app: every sync of a serving copy checks them (api.go).
CREATE INDEX IF NOT EXISTS failovers_open ON failovers(workload_id) WHERE serving_at = 0;
-- Added later; ADD COLUMN IF NOT EXISTS upgrades a database in place.
-- workloads.digest is the build every copy should run (images.go), set at
-- digest_at; instances.digest is the build a copy runs. While a redeploy
-- replaces copies (rollout.go), rollout_at is when it began and rollout_from
-- the build to go back to if the new one fails; rollout_error says why the last did.
ALTER TABLE workloads ADD COLUMN IF NOT EXISTS digest TEXT NOT NULL DEFAULT '';
ALTER TABLE workloads ADD COLUMN IF NOT EXISTS digest_at BIGINT NOT NULL DEFAULT 0;
ALTER TABLE workloads ADD COLUMN IF NOT EXISTS rollout_at BIGINT NOT NULL DEFAULT 0;
ALTER TABLE workloads ADD COLUMN IF NOT EXISTS rollout_from TEXT NOT NULL DEFAULT '';
ALTER TABLE workloads ADD COLUMN IF NOT EXISTS rollout_error TEXT NOT NULL DEFAULT '';
-- desktop_codes: the desktop app signing in through the browser (desktopauth.go,
-- decision 0047). Only the code's hash is kept, with the PKCE challenge the app
-- sent; the app trades the code for a session once, within two minutes.
CREATE TABLE IF NOT EXISTS desktop_codes(
  code_hash TEXT PRIMARY KEY, user_id TEXT NOT NULL, challenge TEXT NOT NULL,
  created_at BIGINT NOT NULL, expires_at BIGINT NOT NULL);
-- source: where an app built from source comes from (JSON, builds.go); '' for an image.
ALTER TABLE workloads ADD COLUMN IF NOT EXISTS source TEXT NOT NULL DEFAULT '';
-- config_rev counts changes to an app's variables and secrets, and each copy
-- records the one it started with (config.go). rollout_config is what to go
-- back to if a change fails; builds.config is the change a build makes when it succeeds.
ALTER TABLE workloads ADD COLUMN IF NOT EXISTS config_rev BIGINT NOT NULL DEFAULT 0;
ALTER TABLE workloads ADD COLUMN IF NOT EXISTS rollout_config TEXT NOT NULL DEFAULT '';
ALTER TABLE workloads ADD COLUMN IF NOT EXISTS rollout_error_at BIGINT NOT NULL DEFAULT 0;
ALTER TABLE instances ADD COLUMN IF NOT EXISTS config_rev BIGINT NOT NULL DEFAULT 0;
ALTER TABLE builds ADD COLUMN IF NOT EXISTS config TEXT NOT NULL DEFAULT '';
-- project: the apps imported together from one repository share this label; '' for the others.
ALTER TABLE workloads ADD COLUMN IF NOT EXISTS project TEXT NOT NULL DEFAULT '';
ALTER TABLE instances ADD COLUMN IF NOT EXISTS digest TEXT NOT NULL DEFAULT '';
-- Health checks (health.go): workloads.health is the app's check (JSON; '' =
-- the default TCP check); each copy's latest result, last failure and restarts
-- come from its agent.
ALTER TABLE workloads ADD COLUMN IF NOT EXISTS health TEXT NOT NULL DEFAULT '';
ALTER TABLE instances ADD COLUMN IF NOT EXISTS health TEXT NOT NULL DEFAULT '';
ALTER TABLE instances ADD COLUMN IF NOT EXISTS health_error TEXT NOT NULL DEFAULT '';
ALTER TABLE instances ADD COLUMN IF NOT EXISTS restarts INTEGER NOT NULL DEFAULT 0;
-- listening: the ports a running copy's app listens on, as its agent reads them
-- (JSON; '' while not known, decision 0032).
ALTER TABLE instances ADD COLUMN IF NOT EXISTS listening TEXT NOT NULL DEFAULT '';
-- Organizations (orgs.go): each person who brings servers has their own
-- server key (users.server_key), and the servers that join with it are theirs.
-- maintainer_code is the invite link for those people, invite_code the one for
-- consumers. The organization-wide server key is gone: servers it brought in
-- become its first admin's, and keep running (an agent uses its key only once).
ALTER TABLE users ADD COLUMN IF NOT EXISTS server_key TEXT UNIQUE;
ALTER TABLE orgs ADD COLUMN IF NOT EXISTS maintainer_code TEXT UNIQUE;
UPDATE orgs SET maintainer_code = replace(gen_random_uuid()::text, '-', '') WHERE maintainer_code IS NULL;
ALTER TABLE orgs DROP COLUMN IF EXISTS server_key;
UPDATE machines m SET owner_id = a.id FROM (SELECT DISTINCT ON (org_id) org_id, id FROM users
  WHERE org_id IS NOT NULL AND org_role = 'admin' ORDER BY org_id, created_at) a WHERE m.org_id = a.org_id AND m.owner_id = '';
UPDATE capacity c SET owner_id = a.id FROM (SELECT DISTINCT ON (org_id) org_id, id FROM users
  WHERE org_id IS NOT NULL AND org_role = 'admin' ORDER BY org_id, created_at) a WHERE c.org_id = a.org_id AND c.owner_id = '';
-- Jobs (jobs.go): a container to run to completion, now or on a schedule. Each
-- run is a workload of kind 'job' with job_id set, so placement, retries,
-- moving off a lost machine and billing are the ones every job already has.
-- schedule is a cron expression read in timezone ('' = run only by hand);
-- next_run_at is when the control plane starts the next run (0 = none).
-- overlap is what a due run does while an earlier one is still going: skip,
-- allow or replace. state is 'active' or 'removed'.
CREATE TABLE IF NOT EXISTS jobs(
  id TEXT PRIMARY KEY, name TEXT NOT NULL UNIQUE, image TEXT NOT NULL, cmd TEXT NOT NULL DEFAULT '[]', env TEXT NOT NULL DEFAULT '{}',
  cpu_milli INTEGER NOT NULL, mem_mb INTEGER NOT NULL, units INTEGER NOT NULL, size TEXT NOT NULL DEFAULT '',
  schedule TEXT NOT NULL DEFAULT '', timezone TEXT NOT NULL DEFAULT 'UTC', enabled BOOLEAN NOT NULL DEFAULT TRUE,
  retries INTEGER NOT NULL DEFAULT 2, max_minutes INTEGER NOT NULL DEFAULT 60, overlap TEXT NOT NULL DEFAULT 'skip',
  next_run_at BIGINT NOT NULL DEFAULT 0, last_run_at BIGINT NOT NULL DEFAULT 0,
  owner TEXT NOT NULL, created_by TEXT NOT NULL, org_id TEXT REFERENCES orgs(id),
  state TEXT NOT NULL DEFAULT 'active', created_at BIGINT NOT NULL);
CREATE INDEX IF NOT EXISTS jobs_due ON jobs(next_run_at) WHERE state = 'active' AND enabled;
-- A run: its job, what started it (schedule or manual), when it was due, its
-- time limit, and a note on why it ended the way it did (skipped, timed out).
ALTER TABLE workloads ADD COLUMN IF NOT EXISTS job_id TEXT NOT NULL DEFAULT '';
ALTER TABLE workloads ADD COLUMN IF NOT EXISTS run_trigger TEXT NOT NULL DEFAULT '';
ALTER TABLE workloads ADD COLUMN IF NOT EXISTS run_due BIGINT NOT NULL DEFAULT 0;
ALTER TABLE workloads ADD COLUMN IF NOT EXISTS run_max_ms BIGINT NOT NULL DEFAULT 0;
ALTER TABLE workloads ADD COLUMN IF NOT EXISTS run_note TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS workloads_job ON workloads(job_id, created_at) WHERE job_id <> '';
-- What each deployed image was built for (arch.go): its platforms as its
-- registry listed them at deploy, e.g. linux/amd64,linux/arm64/v8. A machine
-- that isn't x86 (a Mac's ARM VM) takes only images with a build for its CPU.
-- Lab images are kept here too, read when a lab session is created (labs.go);
-- read_at then also says when the name's tag was last seen pointing here.
CREATE TABLE IF NOT EXISTS image_platforms(
  image TEXT NOT NULL, digest TEXT NOT NULL, platforms TEXT NOT NULL, read_at BIGINT NOT NULL,
  PRIMARY KEY (image, digest));
-- Custom domains (domains.go): a claim of a hostname for an app. status is
-- pending (waiting for the TXT record), verified (proven: serves the app) or
-- taken (another app verified this host first). Only one claim per host can be
-- verified; pending claims never block anyone.
CREATE TABLE IF NOT EXISTS domains(
  id TEXT PRIMARY KEY, host TEXT NOT NULL, workload_id TEXT NOT NULL,
  created_by TEXT NOT NULL, org_id TEXT REFERENCES orgs(id),
  token TEXT NOT NULL, status TEXT NOT NULL DEFAULT 'pending', error TEXT NOT NULL DEFAULT '',
  failures INTEGER NOT NULL DEFAULT 0, pointing BOOLEAN NOT NULL DEFAULT FALSE,
  checked_at BIGINT NOT NULL DEFAULT 0, verified_at BIGINT NOT NULL DEFAULT 0,
  cert_until BIGINT NOT NULL DEFAULT 0, cert_error TEXT NOT NULL DEFAULT '', cert_tried_at BIGINT NOT NULL DEFAULT 0,
  created_at BIGINT NOT NULL);
CREATE UNIQUE INDEX IF NOT EXISTS domains_verified_host ON domains(host) WHERE status = 'verified';
CREATE INDEX IF NOT EXISTS domains_workload ON domains(workload_id);
-- A claim for a shared port of a VPS (vpsdomains.go, decision 0036) names the
-- VPS and its port instead of an app: its workload_id is ''. Each app or VPS
-- claims a host once.
ALTER TABLE domains ADD COLUMN IF NOT EXISTS vps_id TEXT NOT NULL DEFAULT '';
ALTER TABLE domains ADD COLUMN IF NOT EXISTS vps_port INTEGER NOT NULL DEFAULT 0;
DROP INDEX IF EXISTS domains_claim;
CREATE UNIQUE INDEX IF NOT EXISTS domains_claim_of ON domains(host, workload_id, vps_id);
CREATE INDEX IF NOT EXISTS domains_vps ON domains(vps_id) WHERE vps_id <> '';
-- Certificates and the ACME account key for custom domains (autocert's cache),
-- sealed with the secrets key when there is one.
CREATE TABLE IF NOT EXISTS certs(key TEXT PRIMARY KEY, data TEXT NOT NULL, updated_at BIGINT NOT NULL);
-- VPSs (vps.go): a Linux box placed once, on one machine, where it stays. Not a
-- workload: nothing replaces it with a fresh copy. power is what its owner
-- wants (on or off); state is what it is: waiting (for a machine), creating,
-- running, stopped, failed, deleting (removed from its machine once it says
-- so), deleted, or lost (its machine left the platform, taking its disk).
-- generation goes up each time it is placed; restart_seq each time its owner
-- asks for a reboot.
CREATE TABLE IF NOT EXISTS vps(
  id TEXT PRIMARY KEY, name TEXT NOT NULL, image TEXT NOT NULL, tier TEXT NOT NULL DEFAULT 'container',
  size TEXT NOT NULL DEFAULT '', cpu_milli INTEGER NOT NULL, mem_mb INTEGER NOT NULL, units INTEGER NOT NULL,
  created_by TEXT NOT NULL, org_id TEXT REFERENCES orgs(id),
  machine_id TEXT NOT NULL DEFAULT '', generation BIGINT NOT NULL DEFAULT 0,
  power TEXT NOT NULL DEFAULT 'on', state TEXT NOT NULL DEFAULT 'waiting', error TEXT NOT NULL DEFAULT '',
  restart_seq BIGINT NOT NULL DEFAULT 0, host_key TEXT NOT NULL DEFAULT '',
  seen_at BIGINT NOT NULL DEFAULT 0, started_at BIGINT NOT NULL DEFAULT 0,
  created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL, deleted_at BIGINT NOT NULL DEFAULT 0);
CREATE UNIQUE INDEX IF NOT EXISTS vps_name ON vps(name) WHERE state NOT IN ('deleted','lost');
CREATE INDEX IF NOT EXISTS vps_machine ON vps(machine_id);
-- What happened to a VPS, newest first on its page.
CREATE TABLE IF NOT EXISTS vps_events(
  id BIGSERIAL PRIMARY KEY, vps_id TEXT NOT NULL, at BIGINT NOT NULL, what TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS vps_events_vps ON vps_events(vps_id, at);
-- VPS copies (vpscopies.go, decision 0021). disk_mb is the VPS's disk;
-- copy_key the key its packs are sealed with (sealed itself with SECRETS_KEY);
-- copy_seq its newest copy and copied_at when that copy was last known to
-- match the disk; move_after_min how long its machine may be offline before
-- it restarts elsewhere from that copy (0 = wait for the machine).
ALTER TABLE vps ADD COLUMN IF NOT EXISTS disk_mb INTEGER NOT NULL DEFAULT 10240;
ALTER TABLE vps ADD COLUMN IF NOT EXISTS copy_key TEXT NOT NULL DEFAULT '';
ALTER TABLE vps ADD COLUMN IF NOT EXISTS copy_seq BIGINT NOT NULL DEFAULT 0;
ALTER TABLE vps ADD COLUMN IF NOT EXISTS copied_at BIGINT NOT NULL DEFAULT 0;
ALTER TABLE vps ADD COLUMN IF NOT EXISTS copy_bytes BIGINT NOT NULL DEFAULT 0;
ALTER TABLE vps ADD COLUMN IF NOT EXISTS move_after_min INTEGER NOT NULL DEFAULT 5;
-- A pack: changed blocks of one copy, sealed, kept in the object store under
-- key. committed once a copy names it; unused_at once no copy needs it (it is
-- deleted a while later, so a restore under way still finds it).
CREATE TABLE IF NOT EXISTS vps_packs(
  id BIGSERIAL PRIMARY KEY, vps_id TEXT NOT NULL, key TEXT NOT NULL UNIQUE, bytes BIGINT NOT NULL,
  generation BIGINT NOT NULL, created_at BIGINT NOT NULL, committed BOOLEAN NOT NULL DEFAULT FALSE,
  unused_at BIGINT NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS vps_packs_vps ON vps_packs(vps_id);
-- A copy: which blocks went into which pack (vpsdisk.Manifest). A full one
-- (a checkpoint) is the whole disk at seq; the copies after it are changes.
CREATE TABLE IF NOT EXISTS vps_photos(
  vps_id TEXT NOT NULL, seq BIGINT NOT NULL, full_map BOOLEAN NOT NULL, generation BIGINT NOT NULL,
  blocks INTEGER NOT NULL, manifest BYTEA NOT NULL, created_at BIGINT NOT NULL, PRIMARY KEY(vps_id, seq, full_map));
-- The write log (vpslog.go, decision 0022). log_seq is the newest write
-- record the hub has for the VPS, with nothing missing after its newest
-- copy, and logged_at when it came; a copy holds the log up to its log_seq.
-- A batch is records from_seq..to_seq merged, sealed, kept under key; unused
-- once a newer copy holds it (deleted a while later, like packs).
ALTER TABLE vps ADD COLUMN IF NOT EXISTS log_seq BIGINT NOT NULL DEFAULT 0;
ALTER TABLE vps ADD COLUMN IF NOT EXISTS logged_at BIGINT NOT NULL DEFAULT 0;
ALTER TABLE vps_photos ADD COLUMN IF NOT EXISTS log_seq BIGINT NOT NULL DEFAULT 0;
-- lag_budget: seconds the VPS may fall behind the hub before its writes are
-- slowed to what its machine's upload carries (0: never; photos instead).
-- disk_mode, lag_ms, backlog_bytes, upload_bps, throttled: its machine's
-- last word on how far behind it is.
ALTER TABLE vps ADD COLUMN IF NOT EXISTS lag_budget INTEGER NOT NULL DEFAULT 300;
ALTER TABLE vps ADD COLUMN IF NOT EXISTS disk_mode TEXT NOT NULL DEFAULT '';
ALTER TABLE vps ADD COLUMN IF NOT EXISTS lag_ms BIGINT NOT NULL DEFAULT 0;
ALTER TABLE vps ADD COLUMN IF NOT EXISTS backlog_bytes BIGINT NOT NULL DEFAULT 0;
ALTER TABLE vps ADD COLUMN IF NOT EXISTS upload_bps BIGINT NOT NULL DEFAULT 0;
ALTER TABLE vps ADD COLUMN IF NOT EXISTS throttled BOOLEAN NOT NULL DEFAULT FALSE;
CREATE TABLE IF NOT EXISTS vps_log(
  id BIGSERIAL PRIMARY KEY, vps_id TEXT NOT NULL, generation BIGINT NOT NULL, from_seq BIGINT NOT NULL,
  to_seq BIGINT NOT NULL, key TEXT NOT NULL UNIQUE, bytes BIGINT NOT NULL, created_at BIGINT NOT NULL,
  unused_at BIGINT NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS vps_log_vps ON vps_log(vps_id, to_seq);
-- A VPS restarted elsewhere leaves its old disk on the old machine, stopped,
-- with what it had not sent; it is removed there after remove_after (0: not
-- yet; decision 0023: only once a newer placement has sent copies, so the
-- old disk can never be the newest again).
CREATE TABLE IF NOT EXISTS vps_leftovers(
  vps_id TEXT NOT NULL, machine_id TEXT NOT NULL, generation BIGINT NOT NULL, remove_after BIGINT NOT NULL,
  PRIMARY KEY(vps_id, machine_id));
-- Decision 0023. written_gen is the placement (generation) whose machine sent
-- the newest copy or log batch: that placement's disk holds all the copies
-- hold, and maybe more, so a machine that keeps it continues from it instead
-- of restoring. VPSs from before take their generation. move_held is when its
-- machine had been offline long enough for it to move, but no other machine
-- had room: it waits for its machine (0 otherwise).
ALTER TABLE vps ADD COLUMN IF NOT EXISTS written_gen BIGINT NOT NULL DEFAULT -1;
UPDATE vps SET written_gen = generation WHERE written_gen = -1;
ALTER TABLE vps ALTER COLUMN written_gen SET DEFAULT 0;
ALTER TABLE vps ADD COLUMN IF NOT EXISTS move_held BIGINT NOT NULL DEFAULT 0;
-- adopting: its newest placement went to a machine that keeps its newest
-- disk, and continues from it (the page says so while it is created).
ALTER TABLE vps ADD COLUMN IF NOT EXISTS adopting BOOLEAN NOT NULL DEFAULT FALSE;
-- A planned move (vpsmove.go, decision 0024): move_to is the machine its
-- owner moves it to, asked by move_by at move_asked_at; drained_seq is the
-- copy its machine says holds everything it saved, once it stopped it, for
-- placement drained_gen.
ALTER TABLE vps ADD COLUMN IF NOT EXISTS move_to TEXT NOT NULL DEFAULT '';
ALTER TABLE vps ADD COLUMN IF NOT EXISTS move_by TEXT NOT NULL DEFAULT '';
ALTER TABLE vps ADD COLUMN IF NOT EXISTS move_asked_at BIGINT NOT NULL DEFAULT 0;
ALTER TABLE vps ADD COLUMN IF NOT EXISTS drained_seq BIGINT NOT NULL DEFAULT 0;
ALTER TABLE vps ADD COLUMN IF NOT EXISTS drained_gen BIGINT NOT NULL DEFAULT 0;
-- Whether a machine can keep VPS disks (a store that clones files), the room
-- it has for them, and why not.
ALTER TABLE machines ADD COLUMN IF NOT EXISTS vps_store BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE machines ADD COLUMN IF NOT EXISTS vps_room_mb INTEGER NOT NULL DEFAULT 0;
ALTER TABLE machines ADD COLUMN IF NOT EXISTS vps_store_error TEXT NOT NULL DEFAULT '';
-- vps_set_aside: its agent sets an older placement's disk aside before making
-- a VPS again (decision 0023): a VPS may come back to it.
ALTER TABLE machines ADD COLUMN IF NOT EXISTS vps_set_aside BOOLEAN NOT NULL DEFAULT FALSE;
-- How a VPS boots (decision 0035): startup is the command its owner wants
-- kept running; systemd_seq goes up each time they ask to turn systemd on.
-- What its machine last said: boot (systemd or basic), failed_units (systemd's
-- failed services, comma-separated) and boot_note (why it boots basic when it
-- could have systemd). vps_systemd: the machine can start a VPS with systemd.
ALTER TABLE vps ADD COLUMN IF NOT EXISTS startup TEXT NOT NULL DEFAULT '';
ALTER TABLE vps ADD COLUMN IF NOT EXISTS systemd_seq BIGINT NOT NULL DEFAULT 0;
ALTER TABLE vps ADD COLUMN IF NOT EXISTS boot TEXT NOT NULL DEFAULT '';
ALTER TABLE vps ADD COLUMN IF NOT EXISTS failed_units TEXT NOT NULL DEFAULT '';
ALTER TABLE vps ADD COLUMN IF NOT EXISTS boot_note TEXT NOT NULL DEFAULT '';
ALTER TABLE vps ADD COLUMN IF NOT EXISTS doing TEXT NOT NULL DEFAULT '';
-- VPS links (decision 0036): the ports a VPS's owner shares, each with a link
-- (dev: it is a dev server, sent localhost as its host); listening, the ports
-- its programs listen on, as its machine last said (JSON).
CREATE TABLE IF NOT EXISTS vps_ports(
  vps_id TEXT NOT NULL, port INTEGER NOT NULL, dev BOOLEAN NOT NULL DEFAULT FALSE,
  created_by TEXT NOT NULL, created_at BIGINT NOT NULL, PRIMARY KEY (vps_id, port));
ALTER TABLE vps ADD COLUMN IF NOT EXISTS listening TEXT NOT NULL DEFAULT '';
-- Inside a VPS (decision 0037): rescue, its owner starts it in rescue mode;
-- setup, a script run once per change; setup_state and setup_exit, how it
-- went, as its machine last said. machines.vps_can: what a machine's agent
-- can do for a VPS (comma-separated, proto.VPSCan*).
ALTER TABLE vps ADD COLUMN IF NOT EXISTS rescue BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE vps ADD COLUMN IF NOT EXISTS setup TEXT NOT NULL DEFAULT '';
ALTER TABLE vps ADD COLUMN IF NOT EXISTS setup_state TEXT NOT NULL DEFAULT '';
ALTER TABLE vps ADD COLUMN IF NOT EXISTS setup_exit INTEGER NOT NULL DEFAULT 0;
ALTER TABLE machines ADD COLUMN IF NOT EXISTS vps_can TEXT NOT NULL DEFAULT '';
-- Snapshots (decision 0039): a VPS's disk as it was at one moment, to roll it
-- back to. Its machine is asked for a copy at once (vps.copy_now goes up);
-- the copy that answers is pinned: its full map is kept here, and its packs
-- are never marked unused while the snapshot is kept. state: pending
-- (waiting for that copy), ready or failed. daily: taken by the daily
-- schedule (vps.daily_snapshots), which keeps the last 7.
CREATE TABLE IF NOT EXISTS vps_snapshots(
  id TEXT PRIMARY KEY, vps_id TEXT NOT NULL, name TEXT NOT NULL DEFAULT '', daily BOOLEAN NOT NULL DEFAULT FALSE,
  state TEXT NOT NULL DEFAULT 'pending', error TEXT NOT NULL DEFAULT '', copy_now BIGINT NOT NULL,
  seq BIGINT NOT NULL DEFAULT 0, blocks INTEGER NOT NULL DEFAULT 0, manifest BYTEA,
  created_by TEXT NOT NULL DEFAULT '', created_at BIGINT NOT NULL, taken_at BIGINT NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS vps_snapshots_vps ON vps_snapshots(vps_id);
ALTER TABLE vps ADD COLUMN IF NOT EXISTS copy_now BIGINT NOT NULL DEFAULT 0;
ALTER TABLE vps ADD COLUMN IF NOT EXISTS daily_snapshots BOOLEAN NOT NULL DEFAULT FALSE;
-- A planned move that starts later (decision 0041): its machine drains it
-- once move_at has passed; until then programs inside are warned (metadata).
-- 0: it starts at once (or has started).
ALTER TABLE vps ADD COLUMN IF NOT EXISTS move_at BIGINT NOT NULL DEFAULT 0;
-- A planned move that copies first (decision 0054). move_precopy: its new
-- machine (move_to) restores its newest copy ahead of the move while it runs
-- on, and its machine drains it only after; move_ready_seq is the copy the
-- new machine holds in full, move_doing how far it is with the next.
ALTER TABLE vps ADD COLUMN IF NOT EXISTS move_precopy BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE vps ADD COLUMN IF NOT EXISTS move_ready_seq BIGINT NOT NULL DEFAULT 0;
ALTER TABLE vps ADD COLUMN IF NOT EXISTS move_doing TEXT NOT NULL DEFAULT '';
-- A VPS that keeps failing to start on its machine (O-5 in the VPS move test
-- of 2026-12-25): failing_since, as its machine says, is when its tries began
-- to fail with nothing gained since (0: they don't); fail_moves counts the
-- moves that made since it last ran (at most failMovesMax).
ALTER TABLE vps ADD COLUMN IF NOT EXISTS failing_since BIGINT NOT NULL DEFAULT 0;
ALTER TABLE vps ADD COLUMN IF NOT EXISTS fail_moves INTEGER NOT NULL DEFAULT 0;
-- Who may open a shared port's link (decision 0042): comma-separated CIDR
-- ranges; '' for anyone.
ALTER TABLE vps_ports ADD COLUMN IF NOT EXISTS allow TEXT NOT NULL DEFAULT '';
ALTER TABLE machines ADD COLUMN IF NOT EXISTS vps_systemd BOOLEAN NOT NULL DEFAULT FALSE;
-- A fixed place on the network (decision 0044). gateways: servers Meshly
-- rents that carry VPSs' private network, their fixed outgoing address and
-- their own public addresses, over WireGuard. endpoint: where VPSs' tunnels
-- reach it (host:port); egress_ip: the address VPSs' traffic leaves from;
-- public_key: its WireGuard key, as it last said; version goes up whenever
-- what it should do changes, applied is the one it last did, error why that
-- failed; addresses: those on its internet-facing interface, as it last said.
CREATE TABLE IF NOT EXISTS gateways(
  id TEXT PRIMARY KEY, name TEXT NOT NULL, region TEXT NOT NULL DEFAULT '', endpoint TEXT NOT NULL,
  egress_ip TEXT NOT NULL DEFAULT '', token_hash TEXT NOT NULL, public_key TEXT NOT NULL DEFAULT '',
  version BIGINT NOT NULL DEFAULT 1, applied BIGINT NOT NULL DEFAULT 0, error TEXT NOT NULL DEFAULT '',
  addresses TEXT NOT NULL DEFAULT '', last_seen BIGINT NOT NULL DEFAULT 0,
  created_by TEXT NOT NULL DEFAULT '', created_at BIGINT NOT NULL);
-- Public addresses bought for VPSs, each held by one gateway. local_ip: the
-- address as it is on the gateway's interface when the provider translates
-- it (AWS's Elastic IPs: the private address it points to); '' for the same.
-- vps_id: the VPS it is given to ('' while free).
CREATE TABLE IF NOT EXISTS gateway_ips(
  ip TEXT PRIMARY KEY, gateway_id TEXT NOT NULL, local_ip TEXT NOT NULL DEFAULT '',
  vps_id TEXT NOT NULL DEFAULT '', given_at BIGINT NOT NULL DEFAULT 0, created_at BIGINT NOT NULL);
-- Private networks: one /22 of 100.64.0.0/10 for each owner (org:ID, an
-- organization's; user:ID, a person's in the community cloud), carried by
-- one gateway. idx n is the /22 at 100.64.0.0 + n*1024; 0 is the gateways'.
CREATE TABLE IF NOT EXISTS vps_networks(
  owner TEXT PRIMARY KEY, idx INTEGER NOT NULL UNIQUE, gateway_id TEXT NOT NULL DEFAULT '', created_at BIGINT NOT NULL);
-- net_mode: '' (none), private (its network only) or egress (all its traffic
-- through the gateway too); net_ip, its private address, kept for its life;
-- net_owner, its network; wg_key, the WireGuard key its placement wg_gen
-- made; net_error, why its machine couldn't connect it; net_handshake, when
-- its gateway last heard from it.
ALTER TABLE vps ADD COLUMN IF NOT EXISTS net_mode TEXT NOT NULL DEFAULT '';
ALTER TABLE vps ADD COLUMN IF NOT EXISTS net_ip TEXT NOT NULL DEFAULT '';
ALTER TABLE vps ADD COLUMN IF NOT EXISTS net_owner TEXT NOT NULL DEFAULT '';
ALTER TABLE vps ADD COLUMN IF NOT EXISTS wg_key TEXT NOT NULL DEFAULT '';
ALTER TABLE vps ADD COLUMN IF NOT EXISTS wg_gen BIGINT NOT NULL DEFAULT 0;
ALTER TABLE vps ADD COLUMN IF NOT EXISTS net_error TEXT NOT NULL DEFAULT '';
ALTER TABLE vps ADD COLUMN IF NOT EXISTS net_handshake BIGINT NOT NULL DEFAULT 0;
-- firewall_on: what may come in to its public address is only what the
-- rules in firewall (a JSON list of proto.FirewallRule) let in (decision
-- 0045); off, everything. protected: it can't be deleted until its owner
-- turns that off.
ALTER TABLE vps ADD COLUMN IF NOT EXISTS firewall_on BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE vps ADD COLUMN IF NOT EXISTS firewall TEXT NOT NULL DEFAULT '[]';
ALTER TABLE vps ADD COLUMN IF NOT EXISTS protected BOOLEAN NOT NULL DEFAULT FALSE;
-- Who had which address when (private or public): what an abuse report
-- about an address and a time needs. end_at 0: still.
CREATE TABLE IF NOT EXISTS vps_address_history(
  ip TEXT NOT NULL, kind TEXT NOT NULL, vps_id TEXT NOT NULL, vps_name TEXT NOT NULL, owner_id TEXT NOT NULL,
  start_at BIGINT NOT NULL, end_at BIGINT NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS vps_address_history_ip ON vps_address_history(ip, start_at);
-- Ports of a gateway's own shared address that lead to a VPS's port
-- (decision 0071): one address for many VPSs instead of one each. A row
-- stays once closed (vps_id ''), so a port is given again only after
-- closed_at plus forwardCoolDown: whoever used it before is forgotten by then.
CREATE TABLE IF NOT EXISTS vps_forwards(
  gateway_id TEXT NOT NULL, proto TEXT NOT NULL, port INTEGER NOT NULL,
  vps_id TEXT NOT NULL DEFAULT '', to_port INTEGER NOT NULL DEFAULT 0, note TEXT NOT NULL DEFAULT '',
  opened_by TEXT NOT NULL DEFAULT '', opened_at BIGINT NOT NULL DEFAULT 0, closed_at BIGINT NOT NULL DEFAULT 0,
  PRIMARY KEY (gateway_id, proto, port));
CREATE INDEX IF NOT EXISTS vps_forwards_vps ON vps_forwards(vps_id);
-- A person's SSH public keys: every one of them may log in to their VPSs.
CREATE TABLE IF NOT EXISTS ssh_keys(
  id TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE, name TEXT NOT NULL,
  public_key TEXT NOT NULL, fingerprint TEXT NOT NULL, created_at BIGINT NOT NULL, UNIQUE(user_id, fingerprint));
-- Signing in with Google or GitHub (signin.go): each account a person signs in
-- with, at most one of each provider per Meshly account. subject is the
-- provider's own id for them, which never changes; label is what we show (an
-- email for Google, a login for GitHub). email_verified: a provider vouched for
-- the account's email, so another provider vouching for it may join the same
-- account. Accounts made with a password alone have never proved their email.
CREATE TABLE IF NOT EXISTS sign_ins(
  provider TEXT NOT NULL, subject TEXT NOT NULL, user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  label TEXT NOT NULL DEFAULT '', created_at BIGINT NOT NULL, PRIMARY KEY (provider, subject));
CREATE UNIQUE INDEX IF NOT EXISTS sign_ins_user ON sign_ins(user_id, provider);
ALTER TABLE users ADD COLUMN IF NOT EXISTS email_verified BOOLEAN NOT NULL DEFAULT FALSE;
-- The Labs API (labs.go, contracts/labs-api.yaml). A service key: what a
-- learning platform's server calls the API with (key_hash, the SHA-256 of
-- the key; prefix, its first characters, to name it), the websites whose
-- pages may open its terminals (origins, space-separated; empty: any), and
-- the account that pays for its sessions on community machines (payer_id;
-- empty: nobody, the providers' credits are the platform's gift).
CREATE TABLE IF NOT EXISTS lab_keys(
  key_hash TEXT PRIMARY KEY, prefix TEXT NOT NULL, org_id TEXT REFERENCES orgs(id), name TEXT NOT NULL,
  origins TEXT NOT NULL DEFAULT '', payer_id TEXT NOT NULL DEFAULT '', created_at BIGINT NOT NULL,
  revoked_at BIGINT NOT NULL DEFAULT 0);
-- A lab session: one learner's copy of one lab. state is the API's word
-- (starting, ready, stopped, failed, expired, ended); power on or off;
-- generation goes up on a reset (fresh machines); spec is its machines as
-- agents get them; progress, while starting, the agent's last word on it;
-- payer_id, its key's payer when it was made.
CREATE TABLE IF NOT EXISTS lab_sessions(
  id TEXT PRIMARY KEY, org_id TEXT REFERENCES orgs(id), learner TEXT NOT NULL, lab_slug TEXT NOT NULL,
  lab_version TEXT NOT NULL DEFAULT '', payer_id TEXT NOT NULL DEFAULT '', spec TEXT NOT NULL, mem_mb INTEGER NOT NULL, state TEXT NOT NULL,
  power TEXT NOT NULL DEFAULT 'on', progress TEXT NOT NULL DEFAULT '', error TEXT NOT NULL DEFAULT '',
  machine_id TEXT NOT NULL DEFAULT '', generation BIGINT NOT NULL DEFAULT 1, idle_seconds INTEGER NOT NULL,
  created_at BIGINT NOT NULL, expires_at BIGINT NOT NULL, last_active_at BIGINT NOT NULL, ended_at BIGINT NOT NULL DEFAULT 0);
-- stopping: stopped through the API, and its machine hasn't said its machines
-- have stopped yet (a start waits for that, labs.go handleLabPower).
ALTER TABLE lab_sessions ADD COLUMN IF NOT EXISTS stopping BOOLEAN NOT NULL DEFAULT false;
-- arches: the CPU types (Go's names, comma-separated) whose lab machines can
-- run every machine of the session, read from its images when it was created.
-- Sessions made before it count as x86 only, as they ran.
ALTER TABLE lab_sessions ADD COLUMN IF NOT EXISTS arches TEXT NOT NULL DEFAULT 'amd64';
CREATE INDEX IF NOT EXISTS lab_sessions_machine ON lab_sessions(machine_id);
-- A lab session holds at most one open lease (labs.go, syncLabLeases).
CREATE UNIQUE INDEX IF NOT EXISTS leases_lab_open ON leases(instance_id) WHERE role = 'lab' AND end_at = 0;
CREATE UNIQUE INDEX IF NOT EXISTS lab_sessions_live ON lab_sessions(COALESCE(org_id, ''), learner, lab_slug)
  WHERE state IN ('starting','ready','stopped');
-- The same Idempotency-Key and body answer the same session for a day.
CREATE TABLE IF NOT EXISTS lab_idempotency(
  key_hash TEXT NOT NULL, idem TEXT NOT NULL, body_hash TEXT NOT NULL, session_id TEXT NOT NULL,
  status INTEGER NOT NULL, created_at BIGINT NOT NULL, PRIMARY KEY (key_hash, idem));
-- A single-use terminal address: a minute, one session and machine.
CREATE TABLE IF NOT EXISTS lab_tickets(
  ticket_hash TEXT PRIMARY KEY, session_id TEXT NOT NULL, machine TEXT NOT NULL, term_cols INTEGER NOT NULL,
  term_rows INTEGER NOT NULL, origins TEXT NOT NULL DEFAULT '', expires_at BIGINT NOT NULL, used_at BIGINT NOT NULL DEFAULT 0);
-- A single-use pass for a sandbox's terminal (sandboxterminal.go, decision
-- 0053): a minute, one sandbox. who asked for it (a key's prefix, or a
-- person's email) goes with the terminal to the sandbox's machine.
CREATE TABLE IF NOT EXISTS sandbox_tickets(
  ticket_hash TEXT PRIMARY KEY, sandbox_id TEXT NOT NULL, who TEXT NOT NULL, term_cols INTEGER NOT NULL,
  term_rows INTEGER NOT NULL, expires_at BIGINT NOT NULL, used_at BIGINT NOT NULL DEFAULT 0);
-- The labs log (labslog.go, the admin's Labs page): what happened to a lab
-- session or a lab machine, kept two weeks. topic is session, machine,
-- terminal or api; level info, warn or error; org_id the session's or the
-- machine's organization (NULL: the community cloud).
CREATE TABLE IF NOT EXISTS lab_events(
  id BIGSERIAL PRIMARY KEY, at BIGINT NOT NULL, org_id TEXT, session_id TEXT NOT NULL DEFAULT '',
  machine_id TEXT NOT NULL DEFAULT '', topic TEXT NOT NULL, level TEXT NOT NULL, what TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS lab_events_at ON lab_events(at);
-- When a lab key last called the Labs API (to the minute).
ALTER TABLE lab_keys ADD COLUMN IF NOT EXISTS last_used_at BIGINT NOT NULL DEFAULT 0;
-- A single-use pass for a VPS's terminal (tunnel.go): a minute, one VPS and
-- person, for a dashboard served from another host.
CREATE TABLE IF NOT EXISTS vps_tickets(
  ticket_hash TEXT PRIMARY KEY, vps_id TEXT NOT NULL REFERENCES vps(id) ON DELETE CASCADE,
  user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE, expires_at BIGINT NOT NULL,
  used_at BIGINT NOT NULL DEFAULT 0);
-- Whether a machine can run lab sessions (labs.go), why not, and its CPU type.
ALTER TABLE machines ADD COLUMN IF NOT EXISTS labs BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE machines ADD COLUMN IF NOT EXISTS labs_error TEXT NOT NULL DEFAULT '';
ALTER TABLE machines ADD COLUMN IF NOT EXISTS arch TEXT NOT NULL DEFAULT '';
-- What gives its lab machines /dev/kvm: 'pvm' (PVM's, in software), or ''
-- for the CPU's own (proto.HostReport.LabsVM).
ALTER TABLE machines ADD COLUMN IF NOT EXISTS labs_vm TEXT NOT NULL DEFAULT '';
-- password_resets: a request to reset a forgotten password (passwordreset.go,
-- decision 0043). email_key stands for the address (keyed hash), so requests
-- for addresses with no account (kind 'none', no user) hold no address. Only
-- the link token's hash and the code's keyed hash are kept; a row is used at
-- used_at, and kept 48 hours for the daily limits.
CREATE TABLE IF NOT EXISTS password_resets(
  id TEXT PRIMARY KEY, email_key TEXT NOT NULL, user_id TEXT REFERENCES users(id) ON DELETE CASCADE,
  ip TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL, token_hash TEXT NOT NULL DEFAULT '', code_hash TEXT NOT NULL DEFAULT '',
  tries INTEGER NOT NULL DEFAULT 0, created_at BIGINT NOT NULL, expires_at BIGINT NOT NULL, used_at BIGINT NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS password_resets_email ON password_resets(email_key, created_at);
CREATE INDEX IF NOT EXISTS password_resets_ip ON password_resets(ip, created_at);
CREATE INDEX IF NOT EXISTS password_resets_created ON password_resets(created_at);
CREATE INDEX IF NOT EXISTS password_resets_token ON password_resets(token_hash) WHERE token_hash <> '';
-- auth_failures: wrong passwords and reset codes, one row each, kept an hour
-- (throttle.go): past a key's allowance, the next try waits.
CREATE TABLE IF NOT EXISTS auth_failures(key TEXT NOT NULL, at BIGINT NOT NULL);
CREATE INDEX IF NOT EXISTS auth_failures_key ON auth_failures(key, at);
CREATE INDEX IF NOT EXISTS auth_failures_at ON auth_failures(at);
-- Agent sandboxes (sandboxes.go, decision 0046, contracts/sandbox-api.yaml).
-- A sandbox key: what a person's code calls the Sandbox API with (key_hash,
-- the SHA-256 of the key; prefix, its first characters, to name it). Its
-- sandboxes are that person's, and they pay for them on community machines.
CREATE TABLE IF NOT EXISTS sandbox_keys(
  key_hash TEXT PRIMARY KEY, prefix TEXT NOT NULL UNIQUE, user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  name TEXT NOT NULL, created_at BIGINT NOT NULL, last_used_at BIGINT NOT NULL DEFAULT 0, revoked_at BIGINT NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS sandbox_keys_user ON sandbox_keys(user_id);
-- A sandbox is a lab session of kind 'sandbox', with one machine: learner is
-- its own id, lab_slug its template, owner_id (and payer_id) the person whose
-- key made it, key_prefix that key; timeout_seconds is how long it lives once
-- ready, metadata the caller's labels (JSON).
ALTER TABLE lab_sessions ADD COLUMN IF NOT EXISTS kind TEXT NOT NULL DEFAULT 'lab';
ALTER TABLE lab_sessions ADD COLUMN IF NOT EXISTS owner_id TEXT NOT NULL DEFAULT '';
ALTER TABLE lab_sessions ADD COLUMN IF NOT EXISTS key_prefix TEXT NOT NULL DEFAULT '';
ALTER TABLE lab_sessions ADD COLUMN IF NOT EXISTS timeout_seconds INTEGER NOT NULL DEFAULT 0;
ALTER TABLE lab_sessions ADD COLUMN IF NOT EXISTS metadata TEXT NOT NULL DEFAULT '{}';
CREATE INDEX IF NOT EXISTS lab_sessions_owner ON lab_sessions(owner_id, created_at) WHERE kind = 'sandbox';
-- sandboxes: the machine's guest agent answers the sandbox ops (its agent
-- says); sandbox_trusted: the platform's admin trusts it with people's
-- sandboxes. A sandbox goes only where both are true.
ALTER TABLE machines ADD COLUMN IF NOT EXISTS sandboxes BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE machines ADD COLUMN IF NOT EXISTS sandbox_trusted BOOLEAN NOT NULL DEFAULT FALSE;
-- A sandbox's internet (decision 0049): internet is the websites it may
-- reach, as a JSON list ('': none, no network); net_blocked, the last names
-- its machine's filter turned away, as its agent reports them (JSON).
-- sandbox_internet: the machine can give sandboxes the internet through its
-- filter and its owner allows it (meshly labs internet on; its agent says).
ALTER TABLE lab_sessions ADD COLUMN IF NOT EXISTS internet TEXT NOT NULL DEFAULT '';
ALTER TABLE lab_sessions ADD COLUMN IF NOT EXISTS net_blocked TEXT NOT NULL DEFAULT '';
ALTER TABLE machines ADD COLUMN IF NOT EXISTS sandbox_internet BOOLEAN NOT NULL DEFAULT FALSE;
-- The security log (decision 0055, securitylog.go): sign-ups, sign-ins, failed
-- sign-ins and changes to how an account is protected, with the address and
-- browser or app each came from. user_id is '' for a failed sign-in to an email
-- with no account (email_key stands for it). Rows go after a year.
CREATE TABLE IF NOT EXISTS security_events(
  id BIGSERIAL PRIMARY KEY, at BIGINT NOT NULL, user_id TEXT NOT NULL DEFAULT '', email_key TEXT NOT NULL DEFAULT '',
  kind TEXT NOT NULL, method TEXT NOT NULL DEFAULT '', client TEXT NOT NULL DEFAULT '', ip TEXT NOT NULL DEFAULT '',
  user_agent TEXT NOT NULL DEFAULT '', detail TEXT NOT NULL DEFAULT '');
CREATE INDEX IF NOT EXISTS security_events_user ON security_events(user_id, at);
CREATE INDEX IF NOT EXISTS security_events_ip ON security_events(ip, at);
CREATE INDEX IF NOT EXISTS security_events_at ON security_events(at);
-- The release each machine's agent runs (versions.go, decision 0057); empty
-- for agents older than v0.1.0, which don't say.
ALTER TABLE machines ADD COLUMN IF NOT EXISTS agent_version TEXT NOT NULL DEFAULT '';
-- alerts: what each alert last saw and told (labsalert.go, decision 0058):
-- its state, since when, and when and what it last told the team.
CREATE TABLE IF NOT EXISTS alerts(
  name TEXT PRIMARY KEY, state TEXT NOT NULL, since BIGINT NOT NULL,
  told_state TEXT NOT NULL DEFAULT '', told_at BIGINT NOT NULL DEFAULT 0);
-- Real billing (billing.go, decision 0052). A ledger row's kind: usage (a
-- lease's consumer paid), earning (its machine's owner earned), storage (a
-- disk, snapshot or address the person keeps), welcome, purchase (a payment,
-- payment_id), refund, grant (an admin gave or took credits, by_user); rows
-- from before kinds are named from their lease and reason, once.
ALTER TABLE credit_ledger ADD COLUMN IF NOT EXISTS kind TEXT NOT NULL DEFAULT '';
ALTER TABLE credit_ledger ADD COLUMN IF NOT EXISTS payment_id TEXT NOT NULL DEFAULT '';
ALTER TABLE credit_ledger ADD COLUMN IF NOT EXISTS by_user TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS credit_ledger_unnamed ON credit_ledger(id) WHERE kind = '';
UPDATE credit_ledger SET kind = CASE WHEN lease_id != '' AND delta_mc < 0 THEN 'usage' WHEN lease_id != '' THEN 'earning'
  WHEN reason = 'welcome credits' THEN 'welcome' ELSE 'other' END WHERE kind = '';
-- A payment is credited once, and refunded at most once.
CREATE UNIQUE INDEX IF NOT EXISTS credit_ledger_payment ON credit_ledger(payment_id, kind) WHERE payment_id != '';
-- A person's balance, kept by the database as ledger rows are added (the
-- trigger below), so the stop at zero never sums a whole ledger. The first
-- time, with no trigger yet, it is summed once from the ledger; the ledger is
-- locked meanwhile so that no row is counted twice or missed.
CREATE TABLE IF NOT EXISTS credit_balances(user_id TEXT PRIMARY KEY, balance_mc BIGINT NOT NULL);
LOCK TABLE credit_ledger IN SHARE ROW EXCLUSIVE MODE;
INSERT INTO credit_balances(user_id, balance_mc) SELECT user_id, SUM(delta_mc) FROM credit_ledger
WHERE NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'credit_ledger_balance' AND tgrelid = 'credit_ledger'::regclass)
GROUP BY user_id ON CONFLICT (user_id) DO NOTHING;
CREATE OR REPLACE FUNCTION credit_ledger_balance() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  INSERT INTO credit_balances(user_id, balance_mc) VALUES (NEW.user_id, NEW.delta_mc)
  ON CONFLICT (user_id) DO UPDATE SET balance_mc = credit_balances.balance_mc + EXCLUDED.balance_mc;
  RETURN NULL;
END $$;
CREATE OR REPLACE TRIGGER credit_ledger_balance AFTER INSERT ON credit_ledger FOR EACH ROW EXECUTE FUNCTION credit_ledger_balance();
-- The stop at zero (billing.go): when a person's balance last reached zero
-- (out_since; 0 while it is above), when their apps and VPSs were stopped for
-- it (held_at), and when they were last told by email.
CREATE TABLE IF NOT EXISTS billing_status(
  user_id TEXT PRIMARY KEY, out_since BIGINT NOT NULL DEFAULT 0, held_at BIGINT NOT NULL DEFAULT 0,
  low_mailed_at BIGINT NOT NULL DEFAULT 0, out_mailed_at BIGINT NOT NULL DEFAULT 0);
-- When a meter that charges in rounds last did (storagebill.go: storage, once
-- an hour), so that a restart neither skips a round nor charges one twice.
CREATE TABLE IF NOT EXISTS billing_meters(name TEXT PRIMARY KEY, at BIGINT NOT NULL);
-- What the stop at zero stopped, so that credits bring back only that:
-- 'credits' on an app it paused (state 'paused') or a VPS it powered off.
ALTER TABLE workloads ADD COLUMN IF NOT EXISTS held TEXT NOT NULL DEFAULT '';
ALTER TABLE vps ADD COLUMN IF NOT EXISTS held TEXT NOT NULL DEFAULT '';
-- A sandbox's CPUs (millicores): it pays for them as an app does, a unit per
-- quarter core or 256 MB, whichever is more. Labs' sessions keep 0 and pay by
-- memory, as before.
ALTER TABLE lab_sessions ADD COLUMN IF NOT EXISTS cpu_milli INTEGER NOT NULL DEFAULT 0;
-- Buying credits (payments.go, decision 0052): a pack asked for and how it is
-- paid; receipts are numbered in order as payments are made. payment_events
-- keeps which provider webhooks were acted on, so each counts once.
CREATE TABLE IF NOT EXISTS payments(
  id TEXT PRIMARY KEY, user_id TEXT NOT NULL, method TEXT NOT NULL, state TEXT NOT NULL,
  credits BIGINT NOT NULL, amount_minor BIGINT NOT NULL, currency TEXT NOT NULL,
  reference TEXT NOT NULL CONSTRAINT payments_reference_key UNIQUE, their_ref TEXT NOT NULL DEFAULT '',
  provider_ref TEXT NOT NULL DEFAULT '', receipt_no BIGINT, note TEXT NOT NULL DEFAULT '', by_user TEXT NOT NULL DEFAULT '',
  created_at BIGINT NOT NULL, claimed_at BIGINT NOT NULL DEFAULT 0, paid_at BIGINT NOT NULL DEFAULT 0, ended_at BIGINT NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS payments_user ON payments(user_id, created_at);
CREATE INDEX IF NOT EXISTS payments_waiting ON payments(created_at) WHERE state = 'waiting';
CREATE UNIQUE INDEX IF NOT EXISTS payments_provider_ref ON payments(method, provider_ref) WHERE provider_ref != '';
CREATE SEQUENCE IF NOT EXISTS payment_receipts;
CREATE TABLE IF NOT EXISTS payment_events(provider TEXT NOT NULL, event_id TEXT NOT NULL, at BIGINT NOT NULL, PRIMARY KEY (provider, event_id));
-- Pausing a sandbox (sandboxpause.go, decision 0061). on_timeout is what its
-- time running out does: 'end', or 'pause'. paused_at is when it last paused;
-- paused_mb is what its saved memory takes on its machine while it is paused
-- (its agent says), which its payer pays for as for a snapshot.
-- sandbox_pause: the machine's agent can pause sandboxes.
ALTER TABLE lab_sessions ADD COLUMN IF NOT EXISTS on_timeout TEXT NOT NULL DEFAULT 'end';
ALTER TABLE lab_sessions ADD COLUMN IF NOT EXISTS paused_at BIGINT NOT NULL DEFAULT 0;
ALTER TABLE lab_sessions ADD COLUMN IF NOT EXISTS paused_mb INTEGER NOT NULL DEFAULT 0;
ALTER TABLE machines ADD COLUMN IF NOT EXISTS sandbox_pause BOOLEAN NOT NULL DEFAULT FALSE;
-- Sandboxes' preview links (sandboxpreview.go, decision 0062): a shared port
-- of a sandbox, and the preview's name in its link (random: the link is not
-- to be guessed). allow: only these addresses may open it (as vps_ports').
-- sandbox_preview: the machine's guest agent can carry them (its dial op).
CREATE TABLE IF NOT EXISTS sandbox_previews(
  name TEXT PRIMARY KEY, session_id TEXT NOT NULL, port INTEGER NOT NULL, dev BOOLEAN NOT NULL DEFAULT FALSE,
  allow TEXT NOT NULL DEFAULT '', created_at BIGINT NOT NULL, UNIQUE (session_id, port));
ALTER TABLE machines ADD COLUMN IF NOT EXISTS sandbox_preview BOOLEAN NOT NULL DEFAULT FALSE;
-- Sandboxes' API keys (sandboxsecrets.go, decision 0063): a person's keys,
-- each sealed under SECRETS_KEY with its id, and the websites it is for
-- (JSON). lab_sessions.secrets: a sandbox's keys' names (JSON; '': none).
-- sandbox_secrets: the machine's filter can add them.
CREATE TABLE IF NOT EXISTS sandbox_secrets(
  id TEXT PRIMARY KEY, owner_id TEXT NOT NULL, name TEXT NOT NULL, value TEXT NOT NULL, hosts TEXT NOT NULL,
  created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL, UNIQUE (owner_id, name));
ALTER TABLE lab_sessions ADD COLUMN IF NOT EXISTS secrets TEXT NOT NULL DEFAULT '';
ALTER TABLE machines ADD COLUMN IF NOT EXISTS sandbox_secrets BOOLEAN NOT NULL DEFAULT FALSE;
-- Sandboxes' fixed outgoing address (sandboxegress.go, decision 0064):
-- lab_sessions.egress_token: the token its filter shows its gateway ('':
-- this machine's internet); gateways.proxy_port and proxy_pin: where the
-- gateway takes sandboxes' connections and its certificate's key's hash;
-- sandbox_egress: the machine's filter can send them through a gateway.
ALTER TABLE lab_sessions ADD COLUMN IF NOT EXISTS egress_token TEXT NOT NULL DEFAULT '';
ALTER TABLE gateways ADD COLUMN IF NOT EXISTS proxy_port INTEGER NOT NULL DEFAULT 0;
ALTER TABLE gateways ADD COLUMN IF NOT EXISTS proxy_pin TEXT NOT NULL DEFAULT '';
ALTER TABLE machines ADD COLUMN IF NOT EXISTS sandbox_egress BOOLEAN NOT NULL DEFAULT FALSE;
-- Sandbox templates from a Dockerfile (sandboxtemplates.go, decision 0065):
-- each version of a person's template, what it was made from, and its build
-- (a lab_sessions row of kind 'build'); built_at > 0 once built; machines,
-- those that have it (comma-separated, newest first). lab_sessions.template_id:
-- the version a sandbox or a build is of ('': none). sandbox_dockerfile: the
-- machine makes templates from a Dockerfile.
CREATE TABLE IF NOT EXISTS sandbox_templates(
  id TEXT PRIMARY KEY, owner_id TEXT NOT NULL, org_id TEXT NOT NULL DEFAULT '', name TEXT NOT NULL, version INTEGER NOT NULL,
  description TEXT NOT NULL DEFAULT '', dockerfile TEXT NOT NULL, files TEXT NOT NULL DEFAULT '{}', image TEXT NOT NULL,
  mem_mb INTEGER NOT NULL, cpu_milli INTEGER NOT NULL, start_cmd TEXT NOT NULL DEFAULT '', ready_cmd TEXT NOT NULL DEFAULT '',
  build_id TEXT NOT NULL DEFAULT '', log TEXT NOT NULL DEFAULT '', machines TEXT NOT NULL DEFAULT '',
  created_at BIGINT NOT NULL, built_at BIGINT NOT NULL DEFAULT 0, UNIQUE (owner_id, name, version));
CREATE INDEX IF NOT EXISTS sandbox_templates_build ON sandbox_templates(build_id);
ALTER TABLE lab_sessions ADD COLUMN IF NOT EXISTS template_id TEXT NOT NULL DEFAULT '';
ALTER TABLE machines ADD COLUMN IF NOT EXISTS sandbox_dockerfile BOOLEAN NOT NULL DEFAULT FALSE;
-- Sandbox volumes (sandboxvolumes.go, decision 0066): a person's disks that
-- outlive their sandboxes. machine_id: the machine that keeps it ('' until a
-- sandbox with it is placed); formatted: a sandbox had it ready, so it holds
-- what was written to it; session_id: the last sandbox given it, which has it
-- while that sandbox lives; deleted_at > 0: deleted (its machine is told to
-- remove its file for a week). lab_sessions.volumes: a sandbox's volumes
-- (JSON [{id, name, path, slot}]; '': none). sandbox_volumes (machines): the
-- machine gives sandboxes volumes.
CREATE TABLE IF NOT EXISTS sandbox_volumes(
  id TEXT PRIMARY KEY, owner_id TEXT NOT NULL, name TEXT NOT NULL, size_mb INTEGER NOT NULL,
  machine_id TEXT NOT NULL DEFAULT '', formatted BOOLEAN NOT NULL DEFAULT FALSE, session_id TEXT NOT NULL DEFAULT '',
  created_at BIGINT NOT NULL, used_at BIGINT NOT NULL DEFAULT 0, deleted_at BIGINT NOT NULL DEFAULT 0);
CREATE UNIQUE INDEX IF NOT EXISTS sandbox_volumes_name ON sandbox_volumes(owner_id, name) WHERE deleted_at = 0;
CREATE INDEX IF NOT EXISTS sandbox_volumes_session ON sandbox_volumes(session_id);
CREATE INDEX IF NOT EXISTS sandbox_volumes_machine ON sandbox_volumes(machine_id);
ALTER TABLE lab_sessions ADD COLUMN IF NOT EXISTS volumes TEXT NOT NULL DEFAULT '';
ALTER TABLE machines ADD COLUMN IF NOT EXISTS sandbox_volumes BOOLEAN NOT NULL DEFAULT FALSE;
-- Surviving a machine that dies (decision 0067). A volume's copies are a VPS
-- disk's (vps_packs, vps_photos, by its id): generation is its placement
-- (it goes up when it moves, and the copies of an older one are refused);
-- copy_key: the key its copies are sealed with (sealed with SECRETS_KEY);
-- copy_seq, copied_at, copy_bytes: its newest copy; restore: its next
-- machine makes it from its newest copy. sandbox_volume_moves: each machine
-- a volume moved off, told to remove what it kept of it for a week.
-- lab_sessions.on_machine_loss: a sandbox whose machine goes offline fails
-- ('fail') or starts again elsewhere ('restart'); restarts, restarted_at:
-- how often it did, the last time when. sandbox_copies (machines): the
-- machine copies volumes, makes them from copies, and stops restarting
-- sandboxes when it can't reach the control plane.
ALTER TABLE sandbox_volumes ADD COLUMN IF NOT EXISTS generation BIGINT NOT NULL DEFAULT 1;
ALTER TABLE sandbox_volumes ADD COLUMN IF NOT EXISTS copy_key TEXT NOT NULL DEFAULT '';
ALTER TABLE sandbox_volumes ADD COLUMN IF NOT EXISTS copy_seq BIGINT NOT NULL DEFAULT 0;
ALTER TABLE sandbox_volumes ADD COLUMN IF NOT EXISTS copied_at BIGINT NOT NULL DEFAULT 0;
ALTER TABLE sandbox_volumes ADD COLUMN IF NOT EXISTS copy_bytes BIGINT NOT NULL DEFAULT 0;
ALTER TABLE sandbox_volumes ADD COLUMN IF NOT EXISTS restore BOOLEAN NOT NULL DEFAULT FALSE;
CREATE TABLE IF NOT EXISTS sandbox_volume_moves(
  volume_id TEXT NOT NULL, from_machine TEXT NOT NULL, generation BIGINT NOT NULL, at BIGINT NOT NULL,
  PRIMARY KEY (volume_id, generation));
CREATE INDEX IF NOT EXISTS sandbox_volume_moves_from ON sandbox_volume_moves(from_machine);
ALTER TABLE lab_sessions ADD COLUMN IF NOT EXISTS on_machine_loss TEXT NOT NULL DEFAULT 'fail';
ALTER TABLE lab_sessions ADD COLUMN IF NOT EXISTS restarts INTEGER NOT NULL DEFAULT 0;
ALTER TABLE lab_sessions ADD COLUMN IF NOT EXISTS restarted_at BIGINT NOT NULL DEFAULT 0;
ALTER TABLE machines ADD COLUMN IF NOT EXISTS sandbox_copies BOOLEAN NOT NULL DEFAULT FALSE;
-- Labs downloaded ahead (labprefetch.go): labs_prefetch, the machine's agent
-- downloads the labs before it takes lab sessions; labs_ready, it has tried
-- each listed download once; labs_have, the downloads it holds
-- (proto.LabDownloadKey, comma-separated); labs_fetch, its last report (JSON)
-- for the Labs page. A session's downloads are its machines' keys.
ALTER TABLE machines ADD COLUMN IF NOT EXISTS labs_prefetch BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE machines ADD COLUMN IF NOT EXISTS labs_ready BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE machines ADD COLUMN IF NOT EXISTS labs_have TEXT NOT NULL DEFAULT '';
ALTER TABLE machines ADD COLUMN IF NOT EXISTS labs_fetch TEXT NOT NULL DEFAULT '';
ALTER TABLE lab_sessions ADD COLUMN IF NOT EXISTS downloads TEXT NOT NULL DEFAULT '';
-- Use case requests (usecases.go): what someone asked for with the front
-- page's form, and the address to answer to. state: new or done. user_id is
-- set when they were signed in with that address.
CREATE TABLE IF NOT EXISTS use_case_requests(
  id TEXT PRIMARY KEY, email TEXT NOT NULL, need TEXT NOT NULL,
  user_id TEXT, state TEXT NOT NULL DEFAULT 'new', created_at BIGINT NOT NULL,
  done_at BIGINT NOT NULL DEFAULT 0, done_by TEXT);
CREATE INDEX IF NOT EXISTS use_case_requests_new ON use_case_requests(created_at) WHERE state = 'new';
-- Confirming an email address (emailconfirm.go, decision 0078).
-- users.welcome_held: the welcome credits wait until the address is confirmed.
-- email_links: a link sent to email, for them (kind 'confirm') or to make it
-- the account's address ('change'); only the token's hash is kept, 48 hours.
ALTER TABLE users ADD COLUMN IF NOT EXISTS welcome_held BOOLEAN NOT NULL DEFAULT FALSE;
CREATE TABLE IF NOT EXISTS email_links(
  token_hash TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  kind TEXT NOT NULL, email TEXT NOT NULL, created_at BIGINT NOT NULL, expires_at BIGINT NOT NULL,
  used_at BIGINT NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS email_links_user ON email_links(user_id, created_at);
CREATE INDEX IF NOT EXISTS email_links_created ON email_links(created_at);
-- Suspended accounts (suspend.go, decision 0079): since when (0: not), and
-- why, as the person reads it.
ALTER TABLE users ADD COLUMN IF NOT EXISTS suspended_at BIGINT NOT NULL DEFAULT 0;
ALTER TABLE users ADD COLUMN IF NOT EXISTS suspended_why TEXT NOT NULL DEFAULT '';
-- Where an account is signed in (sessions.go); empty for older sessions.
ALTER TABLE sessions ADD COLUMN IF NOT EXISTS created_at BIGINT NOT NULL DEFAULT 0;
ALTER TABLE sessions ADD COLUMN IF NOT EXISTS seen_at BIGINT NOT NULL DEFAULT 0;
ALTER TABLE sessions ADD COLUMN IF NOT EXISTS ip TEXT NOT NULL DEFAULT '';
ALTER TABLE sessions ADD COLUMN IF NOT EXISTS user_agent TEXT NOT NULL DEFAULT '';
-- Addresses whose account was deleted (accountdata.go, decision 0080), as
-- keyed hashes: one that signs up again doesn't get welcome credits again.
CREATE TABLE IF NOT EXISTS deleted_accounts(email_key TEXT PRIMARY KEY, at BIGINT NOT NULL);
`

// active instance states hold capacity and are part of a machine's desired state.
const active = `('assigned','starting','running')`

// openStore connects to PostgreSQL and makes sure the schema is there.
func openStore(url string) (*sql.DB, error) {
	db, err := openPostgres(url)
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("schema: %w", err)
	}
	if err := renameSizes(db); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// endInstance closes an instance's usage record: from the moment it started
// running until now. Leases (and so credits) are closed from these two times.
const endInstance = `ended_at = CASE WHEN started_at > 0 AND ended_at = 0 THEN ? ELSE ended_at END`

func newID(prefix string) string {
	b := make([]byte, 4)
	rand.Read(b)
	return prefix + "-" + hex.EncodeToString(b)
}

func newSecret() string {
	b := make([]byte, 24)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func hashToken(t string) string {
	s := sha256.Sum256([]byte(t))
	return hex.EncodeToString(s[:])
}

func nowMS() int64 { return time.Now().UnixMilli() }

func encodeCmd(c []string) string {
	b, _ := json.Marshal(c)
	return string(b)
}

func decodeCmd(s string) []string {
	var c []string
	json.Unmarshal([]byte(s), &c)
	return c
}

func encodeEnv(e map[string]string) string {
	if len(e) == 0 {
		return "{}"
	}
	b, _ := json.Marshal(e)
	return string(b)
}

func decodeEnv(s string) map[string]string {
	e := map[string]string{}
	json.Unmarshal([]byte(s), &e)
	return e
}

// nullStr turns "" into SQL NULL: an empty org means the community cloud.
func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}
