// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

package healthcheck

import (
	"maps"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/types"
)

// forgetAfter is how long the tracker keeps a shoot that isn't checked anymore, for example because it was deleted.
const forgetAfter = 24 * time.Hour

// tracker remembers since when nodes don't offer all their GPUs. Checks of several shoots can use it at the same time.
type tracker struct {
	mutex sync.Mutex
	// shoots has the namespaces of the control planes as keys, and only holds shoots with broken nodes.
	shoots map[string]trackedShoot
}

type trackedShoot struct {
	// since is keyed by UID, because a new node can have the name of an old one. It is replaced and never changed, so
	// it can be read without the lock.
	since     map[types.UID]time.Time
	updatedAt time.Time
}

func newTracker() *tracker {
	return &tracker{shoots: map[string]trackedShoot{}}
}

// update takes all broken nodes of a shoot and whether they are ready, and returns since when they are broken. The time
// starts when a broken node is ready, and then runs until the node isn't among the broken ones anymore. Nodes whose time
// hasn't started aren't in the result.
func (t *tracker) update(shoot string, now time.Time, broken map[types.UID]bool) map[types.UID]time.Time {
	t.mutex.Lock()
	defer t.mutex.Unlock()

	since := map[types.UID]time.Time{}
	for uid, ready := range broken {
		if start, ok := t.shoots[shoot].since[uid]; ok {
			since[uid] = start
		} else if ready {
			since[uid] = now
		}
	}

	if len(since) > 0 {
		t.shoots[shoot] = trackedShoot{since: since, updatedAt: now}
	} else {
		delete(t.shoots, shoot)
	}
	maps.DeleteFunc(t.shoots, func(_ string, s trackedShoot) bool { return now.Sub(s.updatedAt) > forgetAfter })
	return since
}

// forget drops all nodes of a shoot.
func (t *tracker) forget(shoot string) {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	delete(t.shoots, shoot)
}
