package vpsdisk

import (
	"bytes"
	"crypto/rand"
	"reflect"
	"testing"
)

func ext(logical, physical, length uint64, flags uint32) Extent {
	return Extent{Logical: logical, Physical: physical, Length: length, Flags: flags}
}

// A block whose extents sit in the same place in both photos is unchanged;
// one moved by a write, newly written, or gone, is listed, and so is any block
// whose extents can't be trusted.
func TestChanged(t *testing.T) {
	const B = BlockSize
	size := int64(8 * B)
	prev := []Extent{ext(0, 1000*B, 4*B, 0), ext(6*B, 2000*B, B, 0)}
	next := []Extent{
		ext(0, 1000*B, 2*B, 0),                // blocks 0-1: the same
		ext(2*B, 5000*B, 4096, 0),             // block 2: its first 4 KiB rewritten...
		ext(2*B+4096, 1002*B+4096, B-4096, 0), // ...the rest where it was
		ext(3*B, 1003*B, B, 0),                // block 3: the same
		ext(5*B, 3000*B, B, 0),                // block 5: new
		// block 6: gone (became a hole)
		ext(7*B, 4000*B, B, ExtentDelalloc), // block 7: can't be trusted
	}
	got := Changed(prev, next, size)
	if want := []int64{2, 5, 6, 7}; !reflect.DeepEqual(got, want) {
		t.Fatalf("changed %v, want %v", got, want)
	}
	if got := Changed(nil, next, size); !reflect.DeepEqual(got, []int64{0, 1, 2, 3, 5, 7}) {
		t.Fatalf("first photo: %v", got)
	}
	if got := Changed(prev, prev, size); len(got) != 0 {
		t.Fatalf("nothing written: %v", got)
	}
	// An extent past the end of the disk is ignored.
	if got := Changed(nil, []Extent{ext(9*B, 1, B, 0)}, size); len(got) != 0 {
		t.Fatalf("past the end: %v", got)
	}
}

func TestManifestEncodeMergeCheck(t *testing.T) {
	m := Manifest{
		Packs: []PackRef{{Pack: 7, Blocks: []int64{1, 2, 900}}, {Pack: 9, Blocks: []int64{5}, Pos: []int32{3}}},
		Zeros: []int64{4, 70000},
	}
	got, err := DecodeManifest(m.Encode())
	if err != nil || !reflect.DeepEqual(got, m) {
		t.Fatalf("round trip: %v\n%+v\n%+v", err, got, m)
	}
	if err := m.Check(100000); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []Manifest{
		{Packs: []PackRef{{Pack: 1, Blocks: []int64{3, 2}}}},
		{Packs: []PackRef{{Pack: 1, Blocks: []int64{2}}}, Zeros: []int64{2}},
		{Zeros: []int64{100000}},
		{Packs: []PackRef{{Pack: 1, Blocks: []int64{2}, Pos: []int32{PackBlocks}}}},
	} {
		if bad.Check(100000) == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	if _, err := DecodeManifest([]byte{0xff, 0xff, 0xff}); err == nil {
		t.Fatal("decoded junk")
	}

	// Newer photos win; zeros remove; a checkpoint keeps each block's place.
	first := Manifest{Packs: []PackRef{{Pack: 1, Blocks: []int64{0, 1, 2, 3}}}}
	second := Manifest{Packs: []PackRef{{Pack: 2, Blocks: []int64{1, 5}}}, Zeros: []int64{3}}
	merged := Merge(first, second)
	want := map[int64]Loc{0: {1, 0}, 1: {2, 0}, 2: {1, 2}, 5: {2, 1}}
	if !reflect.DeepEqual(merged, want) {
		t.Fatalf("merged %v", merged)
	}
	full := FullManifest(merged)
	if !reflect.DeepEqual(Merge(full), want) {
		t.Fatalf("a checkpoint changed the map: %+v", full)
	}
	if err := full.Check(10); err != nil {
		t.Fatal(err)
	}
}

func TestPacks(t *testing.T) {
	key := make([]byte, 32)
	rand.Read(key)
	a, b := make([]byte, BlockSize), bytes.Repeat([]byte("meshly "), BlockSize/7+1)[:BlockSize]
	rand.Read(a[:1000])
	sealed, err := SealPack(key, "v-1/7", [][]byte{a, b})
	if err != nil {
		t.Fatal(err)
	}
	if len(sealed) > BlockSize { // a is mostly zeros, b repeats: both compress
		t.Fatalf("sealed %d bytes for two compressible blocks", len(sealed))
	}
	plain, err := OpenPack(key, "v-1/7", sealed)
	if err != nil || !bytes.Equal(plain, append(append([]byte{}, a...), b...)) {
		t.Fatalf("open: %v", err)
	}
	if _, err := OpenPack(key, "v-1/8", sealed); err == nil {
		t.Fatal("a pack opened under another name")
	}
	other := make([]byte, 32)
	if _, err := OpenPack(other, "v-1/7", sealed); err == nil {
		t.Fatal("a pack opened with another key")
	}
	sealed[len(sealed)-1] ^= 1
	if _, err := OpenPack(key, "v-1/7", sealed); err == nil {
		t.Fatal("a changed pack opened")
	}
	if !IsZero(make([]byte, BlockSize)) || IsZero(a) {
		t.Fatal("IsZero")
	}
}
