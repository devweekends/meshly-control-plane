// Package vpsdisk is a VPS's disk and its copies (decision 0021): a raw ext4
// image on a filesystem that clones files instantly (XFS with reflink, or
// btrfs), photographed every minute or so and sent, as the blocks that
// changed, to the control plane, which keeps them in object storage.
//
//	photo    freeze the VPS's filesystem, clone its image, thaw: a consistent
//	         copy in a few milliseconds, with no pause beyond the freeze
//	Changed  which 64 KiB blocks differ between two photos, from where their
//	         data sits on disk (FIEMAP): a block whose extents are the same
//	         physical ones in both clones is unchanged, without reading it
//	pack     blocks compressed (flate) and sealed (AES-256-GCM) with the
//	         VPS's own key, so the control plane and the object store hold
//	         only ciphertext
//	Manifest which blocks a photo put in which pack; merged, the newest copy
//	         of the whole disk, which a restore writes into a new image
//
// This file is the part that is the same on every system; fs_linux.go is the
// filesystem work.
package vpsdisk

import (
	"bytes"
	"compress/flate"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sort"
)

// BlockSize is the unit a copy tracks and ships. Small enough that scattered
// 4 KiB writes don't ship much more than they changed, large enough that a
// manifest stays small (160,000 blocks for a 10 GiB disk).
const BlockSize = 64 << 10

// PackBlocks is the most blocks one pack holds (32 MiB before compression).
const PackBlocks = 512

// Blocks is how many blocks a disk of size bytes has.
func Blocks(size int64) int64 { return (size + BlockSize - 1) / BlockSize }

// Extent is one mapped piece of a file, as FIEMAP reports it.
type Extent struct {
	Logical, Physical, Length uint64
	Flags                     uint32
}

// FIEMAP extent flags (linux/fiemap.h).
const (
	ExtentLast       = 0x1
	ExtentUnknown    = 0x2   // where the data is isn't known
	ExtentDelalloc   = 0x4   // not on disk yet
	ExtentEncoded    = 0x8   // compressed or otherwise transformed
	ExtentNotAligned = 0x100 // packed with other data
	ExtentInline     = 0x200 // in the metadata
	ExtentTail       = 0x400
	ExtentUnwritten  = 0x800 // allocated, reads as zeros
	ExtentShared     = 0x2000
)

// untrusted extents can't be told apart by where they sit: their blocks
// always count as changed.
const untrusted = ExtentUnknown | ExtentDelalloc | ExtentEncoded | ExtentNotAligned | ExtentInline | ExtentTail

// segment is the part of one extent inside one block.
type segment struct {
	off, phys, n uint64 // offset in the block, physical address, length
	unwritten    bool
}

// Changed lists, in order, the blocks of a file of size bytes whose content
// may differ between a clone whose extents were prev and one whose extents are
// next. After a reflink clone, a block nobody wrote to keeps the very same
// physical extents in both, so a block whose extents match is unchanged; any
// other block is listed (it may be a block that now reads as zeros). With prev
// nil, every block next has data in is listed. Extents must be sorted, as
// FIEMAP returns them.
func Changed(prev, next []Extent, size int64) []int64 {
	nb := Blocks(size)
	var out []int64
	ip, in := 0, 0
	for _, r := range touched(prev, next, nb) {
		for b := r[0]; b < r[1]; b++ {
			sp, tp := blockSegments(prev, &ip, b)
			sn, tn := blockSegments(next, &in, b)
			if tp || tn || !sameSegments(sp, sn) {
				out = append(out, b)
			}
		}
	}
	return out
}

// touched is the blocks either list has any extent in, as sorted, merged
// [from, to) ranges.
func touched(a, b []Extent, nb int64) [][2]int64 {
	var rs [][2]int64
	for _, es := range [][]Extent{a, b} {
		for _, e := range es {
			if e.Length == 0 {
				continue
			}
			from := int64(e.Logical / BlockSize)
			to := int64((e.Logical + e.Length + BlockSize - 1) / BlockSize)
			rs = append(rs, [2]int64{from, min(to, nb)})
		}
	}
	sort.Slice(rs, func(i, j int) bool { return rs[i][0] < rs[j][0] })
	var out [][2]int64
	for _, r := range rs {
		if r[0] >= r[1] {
			continue
		}
		if n := len(out); n > 0 && r[0] <= out[n-1][1] {
			out[n-1][1] = max(out[n-1][1], r[1])
			continue
		}
		out = append(out, r)
	}
	return out
}

// blockSegments is what of block b the extents cover, and whether any of
// them can't be trusted. *i is a cursor into es that only moves forward: call
// it for blocks in increasing order.
func blockSegments(es []Extent, i *int, b int64) (segs []segment, untrustedHere bool) {
	start := uint64(b) * BlockSize
	end := start + BlockSize
	for *i < len(es) && es[*i].Logical+es[*i].Length <= start {
		*i++
	}
	for j := *i; j < len(es) && es[j].Logical < end; j++ {
		e := es[j]
		from, to := max(e.Logical, start), min(e.Logical+e.Length, end)
		if from >= to {
			continue
		}
		if e.Flags&untrusted != 0 {
			untrustedHere = true
		}
		segs = append(segs, segment{off: from - start, phys: e.Physical + (from - e.Logical), n: to - from, unwritten: e.Flags&ExtentUnwritten != 0})
	}
	return segs, untrustedHere
}

func sameSegments(a, b []segment) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// IsZero says whether a block holds only zeros: it is shipped as a mark, not
// as data, and restored as a hole.
func IsZero(b []byte) bool {
	for len(b) >= 8 {
		if binary.LittleEndian.Uint64(b) != 0 {
			return false
		}
		b = b[8:]
	}
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

// --- manifests

// PackRef is which blocks a pack holds. Blocks are ascending. Pos, when set,
// is where each block sits in the pack (in a merged map, where only some of a
// pack's blocks are still the newest); unset, block i is at position i.
type PackRef struct {
	Pack   int64   `json:"pack"`
	Blocks []int64 `json:"blocks"`
	Pos    []int32 `json:"pos,omitempty"`
}

// Manifest is a photo: the packs it added, and the blocks that became zeros.
type Manifest struct {
	Packs []PackRef `json:"packs"`
	Zeros []int64   `json:"zeros,omitempty"`
}

// Blocks is how many blocks the manifest names.
func (m Manifest) Blocks() int {
	n := len(m.Zeros)
	for _, p := range m.Packs {
		n += len(p.Blocks)
	}
	return n
}

// Check validates a manifest against a disk of nb blocks: ascending blocks,
// positions in range, no block twice.
func (m Manifest) Check(nb int64) error {
	seen := map[int64]bool{}
	note := func(b int64) error {
		if b < 0 || b >= nb {
			return fmt.Errorf("block %d is outside a disk of %d blocks", b, nb)
		}
		if seen[b] {
			return fmt.Errorf("block %d is named twice", b)
		}
		seen[b] = true
		return nil
	}
	for _, p := range m.Packs {
		if p.Pos != nil && len(p.Pos) != len(p.Blocks) {
			return errors.New("a pack's positions don't match its blocks")
		}
		if len(p.Blocks) > PackBlocks {
			return fmt.Errorf("a pack holds at most %d blocks", PackBlocks)
		}
		for i, b := range p.Blocks {
			if i > 0 && b <= p.Blocks[i-1] {
				return errors.New("a pack's blocks must be ascending")
			}
			if p.Pos != nil && (p.Pos[i] < 0 || p.Pos[i] >= PackBlocks) {
				return errors.New("a block's position is outside its pack")
			}
			if err := note(b); err != nil {
				return err
			}
		}
	}
	for i, b := range m.Zeros {
		if i > 0 && b <= m.Zeros[i-1] {
			return errors.New("zero blocks must be ascending")
		}
		if err := note(b); err != nil {
			return err
		}
	}
	return nil
}

// Encode writes a manifest compactly: counts and pack ids as uvarints, blocks
// as ascending deltas.
func (m Manifest) Encode() []byte {
	var b []byte
	b = binary.AppendUvarint(b, uint64(len(m.Packs)))
	for _, p := range m.Packs {
		b = binary.AppendUvarint(b, uint64(p.Pack))
		b = binary.AppendUvarint(b, uint64(len(p.Blocks)))
		b = appendAscending(b, p.Blocks)
		if p.Pos == nil {
			b = append(b, 0)
			continue
		}
		b = append(b, 1)
		for _, pos := range p.Pos {
			b = binary.AppendUvarint(b, uint64(pos))
		}
	}
	b = binary.AppendUvarint(b, uint64(len(m.Zeros)))
	return appendAscending(b, m.Zeros)
}

func appendAscending(b []byte, xs []int64) []byte {
	prev := int64(0)
	for _, x := range xs {
		b = binary.AppendUvarint(b, uint64(x-prev))
		prev = x
	}
	return b
}

// DecodeManifest reads what Encode wrote.
func DecodeManifest(data []byte) (Manifest, error) {
	r := bytes.NewReader(data)
	u := func() (uint64, error) { return binary.ReadUvarint(r) }
	var m Manifest
	np, err := u()
	if err != nil || np > 1<<20 {
		return m, errors.New("bad manifest")
	}
	for range np {
		pack, err1 := u()
		n, err2 := u()
		if err1 != nil || err2 != nil || n > PackBlocks {
			return m, errors.New("bad manifest")
		}
		p := PackRef{Pack: int64(pack)}
		if p.Blocks, err = readAscending(r, n); err != nil {
			return m, err
		}
		flag, err := r.ReadByte()
		if err != nil {
			return m, errors.New("bad manifest")
		}
		if flag == 1 {
			p.Pos = make([]int32, n)
			for i := range p.Pos {
				v, err := u()
				if err != nil || v >= PackBlocks {
					return m, errors.New("bad manifest")
				}
				p.Pos[i] = int32(v)
			}
		}
		m.Packs = append(m.Packs, p)
	}
	nz, err := u()
	if err != nil || nz > 1<<28 {
		return m, errors.New("bad manifest")
	}
	m.Zeros, err = readAscending(r, nz)
	return m, err
}

func readAscending(r *bytes.Reader, n uint64) ([]int64, error) {
	if n > uint64(r.Len()) { // each takes at least a byte
		return nil, errors.New("bad manifest")
	}
	out := make([]int64, 0, n)
	prev := int64(0)
	for range n {
		d, err := binary.ReadUvarint(r)
		if err != nil {
			return nil, errors.New("bad manifest")
		}
		prev += int64(d)
		out = append(out, prev)
	}
	return out, nil
}

// Loc is where the newest copy of a block is: a pack and its position there.
type Loc struct {
	Pack int64
	Pos  int32
}

// Merge applies photos, oldest first, and returns where each block's newest
// copy is. Blocks that became zeros, or were never written, aren't in it.
func Merge(photos ...Manifest) map[int64]Loc {
	m := map[int64]Loc{}
	for _, ph := range photos {
		for _, p := range ph.Packs {
			for i, b := range p.Blocks {
				pos := int32(i)
				if p.Pos != nil {
					pos = p.Pos[i]
				}
				m[b] = Loc{Pack: p.Pack, Pos: pos}
			}
		}
		for _, b := range ph.Zeros {
			delete(m, b)
		}
	}
	return m
}

// FullManifest is a merged map as one manifest (a checkpoint, or what a
// restore downloads): each pack with the blocks still taken from it.
func FullManifest(m map[int64]Loc) Manifest {
	byPack := map[int64][]int64{}
	for b, l := range m {
		byPack[l.Pack] = append(byPack[l.Pack], b)
	}
	packs := make([]int64, 0, len(byPack))
	for p := range byPack {
		packs = append(packs, p)
	}
	sort.Slice(packs, func(i, j int) bool { return packs[i] < packs[j] })
	var out Manifest
	for _, p := range packs {
		bs := byPack[p]
		sort.Slice(bs, func(i, j int) bool { return bs[i] < bs[j] })
		ref := PackRef{Pack: p, Blocks: bs, Pos: make([]int32, len(bs))}
		for i, b := range bs {
			ref.Pos[i] = m[b].Pos
		}
		out.Packs = append(out.Packs, ref)
	}
	return out
}

// --- packs

var packMagic = []byte("MVP1")

// SealPack compresses blocks (each BlockSize, in order) and seals them with
// key (32 bytes) for the pack named aad: the name is bound in, so a pack can't
// stand in for another.
func SealPack(key []byte, aad string, blocks [][]byte) ([]byte, error) {
	var plain bytes.Buffer
	zw, err := flate.NewWriter(&plain, flate.BestSpeed)
	if err != nil {
		return nil, err
	}
	for _, b := range blocks {
		if len(b) != BlockSize {
			return nil, errors.New("a block is not BlockSize long")
		}
		zw.Write(b)
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	gcm, err := packCipher(key)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	out := append(append([]byte{}, packMagic...), nonce...)
	return gcm.Seal(out, nonce, plain.Bytes(), []byte(aad)), nil
}

// OpenPack checks and opens a pack, and returns its blocks run together.
func OpenPack(key []byte, aad string, data []byte) ([]byte, error) {
	gcm, err := packCipher(key)
	if err != nil {
		return nil, err
	}
	n := len(packMagic) + gcm.NonceSize()
	if len(data) < n || !bytes.Equal(data[:len(packMagic)], packMagic) {
		return nil, errors.New("not a pack")
	}
	plain, err := gcm.Open(nil, data[len(packMagic):n], data[n:], []byte(aad))
	if err != nil {
		return nil, errors.New("the pack doesn't open with this VPS's key, or was changed")
	}
	out, err := io.ReadAll(io.LimitReader(flate.NewReader(bytes.NewReader(plain)), PackBlocks*BlockSize+1))
	if err != nil {
		return nil, fmt.Errorf("pack: %v", err)
	}
	if len(out) > PackBlocks*BlockSize || len(out)%BlockSize != 0 {
		return nil, errors.New("a pack's blocks don't add up")
	}
	return out, nil
}

func packCipher(key []byte) (cipher.AEAD, error) {
	if len(key) != 32 {
		return nil, errors.New("a VPS's copy key is 32 bytes")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}
