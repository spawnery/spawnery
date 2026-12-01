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

package agentserver

import (
	"context"
	"sync"
)

// groupLocks is one lock per name, held only while somebody holds or waits
// for it.
type groupLocks struct {
	mu    sync.Mutex
	locks map[string]*groupLock
}

type groupLock struct {
	held chan struct{}
	refs int
}

// lock waits for name's lock until ctx ends, and returns its release.
func (l *groupLocks) lock(ctx context.Context, name string) (func(), error) {
	l.mu.Lock()
	if l.locks == nil {
		l.locks = map[string]*groupLock{}
	}
	g := l.locks[name]
	if g == nil {
		g = &groupLock{held: make(chan struct{}, 1)}
		l.locks[name] = g
	}
	g.refs++
	l.mu.Unlock()

	forget := func() {
		l.mu.Lock()
		g.refs--
		if g.refs == 0 {
			delete(l.locks, name)
		}
		l.mu.Unlock()
	}
	unlock := func() {
		<-g.held
		forget()
	}
	select {
	case g.held <- struct{}{}:
		return unlock, nil
	default:
	}
	select {
	case g.held <- struct{}{}:
		return unlock, nil
	case <-ctx.Done():
		forget()
		return nil, ctx.Err()
	}
}
