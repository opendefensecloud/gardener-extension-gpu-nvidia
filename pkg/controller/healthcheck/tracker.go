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

// tracker remembers since when something is broken in a shoot. Each check uses it for one kind of problem: nodes that don't
// offer all their GPUs, nodes whose machine type is unknown, or an installation that doesn't work yet. Checks of several
// shoots can use it at the same time.
type tracker struct {
	mutex sync.Mutex
	// shoots has the namespaces of the control planes as keys, and only holds shoots where something is broken.
	shoots map[string]trackedShoot
}

type trackedShoot struct {
	// since is keyed by UID, because a new object can have the name of an old one. It is replaced and never changed, so
	// it can be read without the lock.
	since     map[types.UID]time.Time
	updatedAt time.Time
}

func newTracker() *tracker {
	return &tracker{shoots: map[string]trackedShoot{}}
}

// update takes all broken objects of a shoot and whether their time may start, and returns since when they are broken. For
// a node, the time may start once it is ready. It then runs until the object isn't among the broken ones anymore. Objects
// whose time hasn't started aren't in the result.
func (t *tracker) update(shoot string, now time.Time, broken map[types.UID]bool) map[types.UID]time.Time {
	t.mutex.Lock()
	defer t.mutex.Unlock()

	since := map[types.UID]time.Time{}
	for uid, mayStart := range broken {
		if start, ok := t.shoots[shoot].since[uid]; ok {
			since[uid] = start
		} else if mayStart {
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

// forget drops everything of a shoot.
func (t *tracker) forget(shoot string) {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	delete(t.shoots, shoot)
}
