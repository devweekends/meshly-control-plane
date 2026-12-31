package cp

import (
	"database/sql"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/devweekends/meshly-control-plane/pkg/vpsdisk"
)

// Storage (decision 0052): what people keep costs credits even while nothing
// runs, because somebody keeps it for them. A VPS's disk stays on its machine
// and is copied to the hub whether the VPS is on or off; a snapshot is kept at
// the hub; a public address is rented by the platform. Once an hour the meter
// takes stock of what each person keeps and charges them for it, for the time
// since the last round: one "storage" row in their history. Nobody earns these
// credits: the platform pays for the hub, the gateways and the addresses.
// Inside an organization nobody pays, as for everything else.
//
// What a person keeps:
//   - each community VPS's disk, by its size (disk_mb), from when it is placed
//     until it is deleted: a VPS still waiting for a machine has no disk yet,
//     and a lost one has none any more;
//   - each ready snapshot of such a VPS, by what it holds (its blocks);
//   - each public address given to such a VPS;
//   - each paused sandbox (decision 0061) on a community machine, by the
//     memory it saved there (paused_mb, as its agent says), at the snapshot
//     rate: its disk is a copy of its template's and costs nothing more;
//   - each sandbox volume (decision 0066) kept on a community machine, by
//     its size, at the disk rate, from when a sandbox with it was placed
//     until it is deleted.
//
// Taking stock once an hour means a thing kept for part of an hour counts for
// the whole hour if it is there at the round, and not at all if it is gone by
// then; over a month the two come out about even. Rates are BillingConfig's
// DiskRate, SnapshotRate and IPRate; 0 makes that thing free.

const (
	// storageRound is how often storage is charged.
	storageRound = time.Hour
	// storageMaxRound caps a late round (the control plane was down): it
	// charges for at most this long, at what is kept now.
	storageMaxRound = 24 * time.Hour
	// storeKept is a VPS whose disk is kept for its community owner.
	storeKept = `vps.org_id IS NULL AND vps.state NOT IN ('` + vpsWaiting + `','` + vpsLost + `','` + vpsDeleted + `')`
)

// storeHeld is what one person keeps.
type storeHeld struct {
	disks, diskMB, snaps, snapBlocks, ips int64
	paused, pausedMB                      int64 // paused sandboxes, and the memory they saved
	volumes, volumeMB                     int64 // sandbox volumes, and their sizes
}

// storageMC is what h costs, in millicredits, kept for d.
func (s *Server) storageMC(h storeHeld, d time.Duration) int64 {
	b := s.cfg.Billing
	perHour := float64(h.diskMB)/1024*b.DiskRate +
		float64(h.snapBlocks*vpsdisk.BlockSize)/(1<<30)*b.SnapshotRate +
		float64(h.ips)*b.IPRate +
		float64(h.pausedMB)/1024*b.SnapshotRate +
		float64(h.volumeMB)/1024*b.DiskRate
	return int64(math.Round(perHour * 1000 * d.Hours()))
}

// storeHoldings is what everyone (or, with a userID, one person) keeps now.
func storeHoldings(q interface {
	Query(string, ...any) (*sql.Rows, error)
}, userID string) (map[string]storeHeld, error) {
	who, whoSandbox, whoVolume, args := "", "", "", []any{}
	if userID != "" {
		who, whoSandbox, whoVolume, args = ` AND vps.created_by = ?`, ` AND s.payer_id = ?`, ` AND v.owner_id = ?`, []any{userID, userID, userID, userID, userID}
	}
	rows, err := q.Query(`SELECT u, SUM(disks), SUM(disk_mb), SUM(snaps), SUM(blocks), SUM(ips), SUM(paused), SUM(paused_mb), SUM(vols), SUM(vol_mb) FROM (
  SELECT vps.created_by AS u, 1 AS disks, vps.disk_mb AS disk_mb, 0 AS snaps, 0 AS blocks, 0 AS ips, 0 AS paused, 0 AS paused_mb, 0 AS vols, 0 AS vol_mb
    FROM vps WHERE `+storeKept+who+`
  UNION ALL SELECT vps.created_by, 0, 0, 1, sn.blocks, 0, 0, 0, 0, 0
    FROM vps_snapshots sn JOIN vps ON vps.id = sn.vps_id
    WHERE sn.state = 'ready' AND vps.org_id IS NULL AND vps.state != '`+vpsDeleted+`'`+who+`
  UNION ALL SELECT vps.created_by, 0, 0, 0, 0, 1, 0, 0, 0, 0
    FROM gateway_ips g JOIN vps ON vps.id = g.vps_id
    WHERE vps.org_id IS NULL AND vps.state != '`+vpsDeleted+`'`+who+`
  UNION ALL SELECT s.payer_id, 0, 0, 0, 0, 0, 1, s.paused_mb, 0, 0
    FROM lab_sessions s JOIN machines m ON m.id = s.machine_id
    WHERE s.kind = 'sandbox' AND s.state = 'stopped' AND s.payer_id != '' AND m.org_id IS NULL`+whoSandbox+`
  UNION ALL SELECT v.owner_id, 0, 0, 0, 0, 0, 0, 0, 1, v.size_mb
    FROM sandbox_volumes v JOIN machines m ON m.id = v.machine_id
    WHERE v.deleted_at = 0 AND m.org_id IS NULL`+whoVolume+`
) x GROUP BY u`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]storeHeld{}
	for rows.Next() {
		var u string
		var h storeHeld
		if err := rows.Scan(&u, &h.disks, &h.diskMB, &h.snaps, &h.snapBlocks, &h.ips, &h.paused, &h.pausedMB, &h.volumes, &h.volumeMB); err != nil {
			return nil, err
		}
		out[u] = h
	}
	return out, rows.Err()
}

// storageOnce charges for what people keep, once an hour (see above). The
// first round on a database only starts the clock.
func (s *Server) storageOnce(now int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var last int64
	switch err := tx.QueryRow(`SELECT at FROM billing_meters WHERE name = 'storage' FOR UPDATE`).Scan(&last); {
	case err == sql.ErrNoRows:
		if _, err := tx.Exec(`INSERT INTO billing_meters(name, at) VALUES ('storage', ?) ON CONFLICT (name) DO NOTHING`, now); err != nil {
			return err
		}
		return tx.Commit()
	case err != nil:
		return err
	}
	if now-last < storageRound.Milliseconds() {
		return nil
	}
	d := min(time.Duration(now-last)*time.Millisecond, storageMaxRound)
	held, err := storeHoldings(tx, "")
	if err != nil {
		return err
	}
	for user, h := range held {
		if mc := s.storageMC(h, d); mc > 0 {
			if _, err := tx.Exec(`INSERT INTO credit_ledger(user_id, delta_mc, reason, kind, at) VALUES (?,?,?,'storage',?)`,
				user, -mc, storageReason(h, d), now); err != nil {
				return err
			}
		}
	}
	if _, err := tx.Exec(`UPDATE billing_meters SET at = ? WHERE name = 'storage'`, now); err != nil {
		return err
	}
	return tx.Commit()
}

// storageReason is a storage row's line in someone's history: "kept for an
// hour: 2 VPS disks (20 GB), 1 snapshot (1.5 GB), 1 public address".
func storageReason(h storeHeld, d time.Duration) string {
	var parts []string
	if h.disks > 0 {
		parts = append(parts, fmt.Sprintf("%s (%s)", plural(h.disks, "VPS disk"), sizeWords(h.diskMB<<20)))
	}
	if h.snaps > 0 {
		parts = append(parts, fmt.Sprintf("%s (%s)", plural(h.snaps, "snapshot"), sizeWords(h.snapBlocks*vpsdisk.BlockSize)))
	}
	if h.ips > 0 {
		parts = append(parts, plural(h.ips, "public address"))
	}
	if h.paused > 0 {
		parts = append(parts, fmt.Sprintf("%s (%s)", plural(h.paused, "paused sandbox"), sizeWords(h.pausedMB<<20)))
	}
	if h.volumes > 0 {
		parts = append(parts, fmt.Sprintf("%s (%s)", plural(h.volumes, "sandbox volume"), sizeWords(h.volumeMB<<20)))
	}
	return "kept for " + roughly(d) + ": " + strings.Join(parts, ", ")
}

// plural is "1 snapshot", "2 snapshots", "3 public addresses", "2 paused sandboxes".
func plural(n int64, one string) string {
	if n == 1 {
		return "1 " + one
	}
	if strings.HasSuffix(one, "s") || strings.HasSuffix(one, "x") {
		return fmt.Sprintf("%d %ses", n, one)
	}
	return fmt.Sprintf("%d %ss", n, one)
}

// sizeWords is bytes as people read a disk's size: "20 GB", "1.5 GB", "300 MB".
func sizeWords(b int64) string {
	gb := float64(b) / (1 << 30)
	switch {
	case gb >= 10:
		return fmt.Sprintf("%.0f GB", gb)
	case gb >= 1:
		return strings.TrimSuffix(fmt.Sprintf("%.1f", gb), ".0") + " GB"
	}
	return fmt.Sprintf("%.0f MB", float64(b)/(1<<20))
}
