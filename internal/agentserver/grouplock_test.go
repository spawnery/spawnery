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
	"errors"
	"testing"
)

func TestAWaiterWhoseContextEndsGivesUpAndLeavesNoLockBehind(t *testing.T) {
	var l groupLocks
	release, err := l.lock(context.Background(), "ns/a")
	if err != nil {
		t.Fatalf("lock: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := l.lock(ctx, "ns/a"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled while the lock is held", err)
	}

	release()
	if len(l.locks) != 0 {
		t.Fatalf("%d locks remain after every holder and waiter left", len(l.locks))
	}
	again, err := l.lock(ctx, "ns/a")
	if err != nil {
		t.Fatalf("a free lock was refused to a caller whose context had ended: %v", err)
	}
	again()
}

func TestOneNamesLockDoesNotHoldAnother(t *testing.T) {
	var l groupLocks
	releaseA, err := l.lock(context.Background(), "ns/a")
	if err != nil {
		t.Fatalf("lock a: %v", err)
	}
	defer releaseA()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	releaseB, err := l.lock(ctx, "ns/b")
	if err != nil {
		t.Fatalf("b waited on a: %v", err)
	}
	releaseB()
}
