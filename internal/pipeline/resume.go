package pipeline

import (
	"metaflow/internal/index"
	"metaflow/internal/model"
)

// ConfirmedKeys returns the idempotency keys of every event in the committed
// pages. A resumed run replays the sources but drops these before indexing,
// so pages are never duplicated and repair-by-offset is exact.
func ConfirmedKeys(dir string, pages []index.PageMeta) (map[model.Key]struct{}, error) {
	keys := make(map[model.Key]struct{})
	r, err := index.OpenPages(dir, pages)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	err = r.EachPage(func(_ int, evs []model.Event) error {
		for _, ev := range evs {
			keys[ev.Key()] = struct{}{}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return keys, nil
}
