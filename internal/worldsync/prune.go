/*
Copyright paul_wtf.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package worldsync

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"
)

type ObjectCache map[string][]string

type PruneRequest struct {
	Current  Manifest
	Replaced *Manifest
	Policy   Retention
	Pin      int64
	Cache    ObjectCache
	Sweep    bool
	Now      time.Time
}

// Prune runs under the world's lease, right after a manifest commit. The
// sweep is safe only there: no other writer can have uploaded an object
// whose manifest is still to come.
func Prune(ctx context.Context, st Store, prefix string, req PruneRequest) (int, error) {
	entries, err := ListHistory(ctx, st, prefix)
	if err != nil {
		return 0, err
	}
	points := []Point{{Generation: req.Current.Generation, Taken: req.Current.TakenAt(time.Time{})}}
	var older, kept, dropped []HistoryEntry
	for _, e := range entries {
		if e.Generation >= req.Current.Generation {
			dropped = append(dropped, e)
			continue
		}
		older = append(older, e)
		points = append(points, e.Point)
	}
	keep := req.Policy.Select(points)
	expired := req.Policy.Expired(points, req.Now)
	for i, e := range older {
		if (keep[i+1] && !expired[i+1]) || e.Generation == req.Pin {
			kept = append(kept, e)
		} else {
			dropped = append(dropped, e)
		}
	}

	cache := req.Cache
	if cache == nil {
		cache = ObjectCache{}
	}
	named := map[string]bool{}
	for _, f := range req.Current.Files {
		named[f.Object] = true
	}
	if err := foldObjects(ctx, st, kept, cache, req.Cache != nil, named); err != nil {
		return 0, err
	}
	candidates := map[string]bool{}
	if req.Replaced != nil {
		for _, f := range req.Replaced.Files {
			candidates[f.Object] = true
		}
	}
	if err := foldObjects(ctx, st, dropped, cache, false, candidates); err != nil {
		return 0, err
	}

	// Entries first: an entry whose objects are gone would restore a broken world.
	var errs []error
	for _, e := range dropped {
		if err := st.Delete(ctx, e.Key); err != nil {
			errs = append(errs, err)
			continue
		}
		delete(cache, e.Key)
	}
	if len(errs) > 0 {
		return 0, errors.Join(errs...)
	}
	deleted := 0
	for o := range candidates {
		if named[o] {
			continue
		}
		if err := st.Delete(ctx, prefix+o); err != nil {
			errs = append(errs, err)
			continue
		}
		deleted++
	}
	if req.Sweep {
		for _, dir := range []string{ObjectsDir, PacksDir} {
			keys, err := st.List(ctx, prefix+dir)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			for _, k := range keys {
				if named[strings.TrimPrefix(k, prefix)] {
					continue
				}
				if err := st.Delete(ctx, k); err != nil {
					errs = append(errs, err)
					continue
				}
				deleted++
			}
		}
	}
	keptKeys := map[string]bool{}
	for _, e := range kept {
		keptKeys[e.Key] = true
	}
	for k := range cache {
		if !keptKeys[k] {
			delete(cache, k)
		}
	}
	return deleted, errors.Join(errs...)
}

// foldObjects adds what entries name to one set, since consecutive
// generations name mostly the same objects. It skips an entry that is gone:
// nothing can restore it, and nothing it named is kept by it.
func foldObjects(ctx context.Context, st Store, entries []HistoryEntry, cache ObjectCache, remember bool, into map[string]bool) error {
	var missing []HistoryEntry
	for _, e := range entries {
		if objs, ok := cache[e.Key]; ok {
			for _, o := range objs {
				into[o] = true
			}
		} else {
			missing = append(missing, e)
		}
	}
	var mu sync.Mutex
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(uploadParallel)
	for _, e := range missing {
		g.Go(func() error {
			objs, err := historyObjects(gctx, st, e.Key)
			if errors.Is(err, ErrNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			mu.Lock()
			for _, o := range objs {
				into[o] = true
			}
			if remember {
				cache[e.Key] = objs
			}
			mu.Unlock()
			return nil
		})
	}
	return g.Wait()
}
