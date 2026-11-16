package store

import (
	"bytes"
	"slices"
	"sort"
)

// Bitset is an immutable copy-on-write bitmap indexed by FileID.
type Bitset struct {
	words []uint64
}

// Has reports whether id is present in the bitmap.
func (b *Bitset) Has(id uint32) bool {
	if b == nil {
		return false
	}
	w := int(id >> 6)
	if w >= len(b.words) {
		return false
	}
	return (b.words[w] & (1 << (id & 63))) != 0
}

// CloneWithMap returns a copy of b with every true key in ids set.
func (b *Bitset) CloneWithMap(ids map[uint32]bool) *Bitset {
	if len(ids) == 0 {
		return b
	}
	var maxID uint32
	any := false
	for id, yes := range ids {
		if !yes {
			continue
		}
		if !any || id > maxID {
			maxID = id
		}
		any = true
	}
	if !any {
		return b
	}
	need := int(maxID>>6) + 1
	if b != nil && len(b.words) > need {
		need = len(b.words)
	}
	words := make([]uint64, need)
	if b != nil {
		copy(words, b.words)
	}
	for id, yes := range ids {
		if yes {
			words[id>>6] |= 1 << (id & 63)
		}
	}
	return &Bitset{words: words}
}

type gramBatch struct {
	id    uint32
	grams []uint32
}

// filterSortedIDs removes any id marked in deleted from a sorted unique slice.
// When nothing is removed, ids is returned capped to prevent caller appends from aliasing.
func filterSortedIDs(ids []uint32, deleted *Bitset) []uint32 {
	if len(ids) == 0 || deleted == nil {
		return capSlice(ids)
	}
	firstDrop := -1
	for i, id := range ids {
		if deleted.Has(id) {
			firstDrop = i
			break
		}
	}
	if firstDrop < 0 {
		return capSlice(ids)
	}
	out := make([]uint32, firstDrop, len(ids)-1)
	copy(out, ids[:firstDrop])
	for _, id := range ids[firstDrop+1:] {
		if !deleted.Has(id) {
			out = append(out, id)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// mergeSortedUnique returns the sorted unique union of two ascending slices.
func mergeSortedUnique(a, b []uint32) []uint32 {
	if len(a) == 0 {
		return capSlice(b)
	}
	if len(b) == 0 {
		return capSlice(a)
	}
	out := make([]uint32, 0, len(a)+len(b))
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		switch {
		case a[i] < b[j]:
			out = append(out, a[i])
			i++
		case b[j] < a[i]:
			out = append(out, b[j])
			j++
		default:
			out = append(out, a[i])
			i++
			j++
		}
	}
	if i < len(a) {
		out = append(out, a[i:]...)
	}
	if j < len(b) {
		out = append(out, b[j:]...)
	}
	return out
}

func capSlice(ids []uint32) []uint32 {
	if len(ids) == 0 {
		return nil
	}
	return ids[:len(ids):len(ids)]
}

func filterIDMap(ids []uint32, drop map[uint32]bool) []uint32 {
	if len(ids) == 0 || len(drop) == 0 {
		return capSlice(ids)
	}
	firstDrop := -1
	for i, id := range ids {
		if drop[id] {
			firstDrop = i
			break
		}
	}
	if firstDrop < 0 {
		return capSlice(ids)
	}
	out := make([]uint32, firstDrop, len(ids)-1)
	copy(out, ids[:firstDrop])
	for _, id := range ids[firstDrop+1:] {
		if !drop[id] {
			out = append(out, id)
		}
	}
	return out
}

// updateDelta produces an updated sorted delta posting map without mutating prev.
func updateDelta(prev map[uint32][]uint32, drop map[uint32]bool, batches []gramBatch) map[uint32][]uint32 {
	if len(drop) == 0 && len(batches) == 0 {
		return prev
	}
	next := make(map[uint32][]uint32, len(prev)+len(batches))
	for gram, ids := range prev {
		kept := filterIDMap(ids, drop)
		if len(kept) > 0 {
			next[gram] = kept
		}
	}
	if len(batches) == 0 {
		if len(next) == 0 {
			return nil
		}
		return next
	}
	touched := make(map[uint32]bool)
	for _, b := range batches {
		for _, gram := range b.grams {
			next[gram] = append(next[gram], b.id)
			touched[gram] = true
		}
	}
	for gram := range touched {
		ids := next[gram]
		if len(ids) > 1 && !isUniqueSorted(ids) {
			slices.Sort(ids)
			ids = slices.Compact(ids)
		}
		next[gram] = capSlice(ids)
	}
	return next
}

// applySmallFileUpdate patches prev in O(k log N + N copy) instead of allocating a 50k map+sort.
func applySmallFileUpdate(
	prev []FileRecord,
	update Update,
	dropped map[uint32]bool,
	dropPostings map[uint32]bool,
	nextID *uint32,
) ([]FileRecord, []gramBatch, map[uint32]bool, func(string) bool) {
	recs := make([]FileRecord, len(prev), len(prev)+len(update.Upserts))
	copy(recs, prev)
	idxByPath := make(map[string]int, len(update.Upserts)+len(update.Grams)+len(update.Symbols))
	findRec := func(path string) (int, bool) {
		if idx, ok := idxByPath[path]; ok {
			return idx, true
		}
		idx := sort.Search(len(prev), func(i int) bool { return prev[i].Path >= path })
		if idx < len(prev) && prev[idx].Path == path {
			idxByPath[path] = idx
			return idx, true
		}
		return -1, false
	}
	added := false
	for _, in := range update.Upserts {
		lower, nameStart := foldPath(in.Path)
		if idx, ok := findRec(in.Path); ok {
			rec := recs[idx]
			if rec.Size != in.Size || !bytes.Equal(rec.Hash, in.Hash) || (in.Mtime != 0 && rec.Mtime != 0 && rec.Mtime != in.Mtime) {
				rec.Size = in.Size
				rec.Hash = cloneBytes(in.Hash)
				rec.Trigrammed = false
				rec.Symbolled = false
				dropped[rec.ID] = true
				dropPostings[rec.ID] = true
			}
			rec.Mtime = in.Mtime
			rec.Lower = lower
			rec.NameStart = nameStart
			recs[idx] = rec
			continue
		}
		recs = append(recs, FileRecord{
			ID:        *nextID,
			Path:      in.Path,
			Size:      in.Size,
			Mtime:     in.Mtime,
			Hash:      cloneBytes(in.Hash),
			Lower:     lower,
			NameStart: nameStart,
		})
		idxByPath[in.Path] = len(recs) - 1
		*nextID++
		added = true
	}
	gramBatches := make([]gramBatch, 0, len(update.Grams))
	for _, g := range update.Grams {
		idx, ok := findRec(g.Path)
		if !ok {
			continue
		}
		rec := recs[idx]
		dropPostings[rec.ID] = true
		rec.Trigrammed = true
		recs[idx] = rec
		gramBatches = append(gramBatches, gramBatch{id: rec.ID, grams: uniqueU32(g.Grams)})
	}
	replaced := map[uint32]bool{}
	for _, batch := range update.Symbols {
		idx, ok := findRec(batch.Path)
		if !ok {
			continue
		}
		rec := recs[idx]
		replaced[rec.ID] = true
		rec.Symbolled = true
		recs[idx] = rec
	}
	if added {
		sort.Slice(recs, func(i, j int) bool { return recs[i].Path < recs[j].Path })
	}
	hasPath := func(path string) bool {
		_, ok := findRec(path)
		return ok
	}
	return recs, gramBatches, replaced, hasPath
}
