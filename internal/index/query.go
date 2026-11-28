package index

import (
	"sort"

	"archive/internal/store"
)

// Querier serves random-access lookups over the committed chunk prefix.
// Chunks are decoded lazily and cached; a Querier is bound to one
// checkpoint snapshot (committed count) so concurrent commits never
// change its view.
type Querier struct {
	store     *store.ChunkStore
	committed int
	cache     map[int]chunkView
}

type chunkView struct {
	asset   string
	entries []Entry
}

// NewQuerier opens a view over the first committed chunks.
func NewQuerier(cs *store.ChunkStore, committed int) *Querier {
	return &Querier{store: cs, committed: committed, cache: map[int]chunkView{}}
}

func (q *Querier) chunk(no int) (chunkView, error) {
	if v, ok := q.cache[no]; ok {
		return v, nil
	}
	payload, _, err := q.store.ReadChunk(no)
	if err != nil {
		return chunkView{}, err
	}
	asset, _, entries, err := DecodeChunk(payload)
	if err != nil {
		return chunkView{}, err
	}
	v := chunkView{asset: asset, entries: entries}
	q.cache[no] = v
	return v, nil
}

// Query returns the keyframe entry with the greatest PTS <= target for
// the given asset and stream, i.e. the random-access point to start
// decoding from.
func (q *Querier) Query(assetID string, stream int, target int64) (Entry, bool, error) {
	var best Entry
	found := false
	for no := 0; no < q.committed; no++ {
		v, err := q.chunk(no)
		if err != nil {
			return Entry{}, false, err
		}
		if v.asset != assetID {
			continue
		}
		// Entries are sorted by (stream, PTS): binary search the last
		// entry of this stream with PTS <= target.
		i := sort.Search(len(v.entries), func(i int) bool {
			e := v.entries[i]
			return e.StreamIndex > stream || (e.StreamIndex == stream && e.PTS > target)
		}) - 1
		if i < 0 || v.entries[i].StreamIndex != stream {
			continue
		}
		if !found || v.entries[i].PTS > best.PTS {
			best, found = v.entries[i], true
		}
	}
	return best, found, nil
}

// Entries returns all registered entries of one asset (for verification
// and brute-force cross-checks).
func (q *Querier) Entries(assetID string) ([]Entry, error) {
	var out []Entry
	for no := 0; no < q.committed; no++ {
		v, err := q.chunk(no)
		if err != nil {
			return nil, err
		}
		if v.asset == assetID {
			out = append(out, v.entries...)
		}
	}
	return out, nil
}
