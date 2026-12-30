// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

package healthcheck

import (
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/types"
)

// These tests look into the tracker, because nothing outside shows whether it lets go of old entries.
var _ = Describe("Tracker", func() {
	const ready, notReady = true, false

	var (
		t     *tracker
		start = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	)

	BeforeEach(func() {
		t = newTracker()
	})

	It("remembers when it first saw a broken node", func() {
		Expect(t.update("shoot", start, map[types.UID]bool{"a": ready})).To(Equal(map[types.UID]time.Time{"a": start}))
		Expect(t.update("shoot", start.Add(time.Minute), map[types.UID]bool{"a": ready, "b": ready})).
			To(Equal(map[types.UID]time.Time{"a": start, "b": start.Add(time.Minute)}))
	})

	It("starts the time only for a node that is ready, and then doesn't stop it", func() {
		Expect(t.update("shoot", start, map[types.UID]bool{"a": notReady})).To(BeEmpty())
		Expect(t.update("shoot", start.Add(time.Minute), map[types.UID]bool{"a": ready})).To(HaveKeyWithValue(types.UID("a"), start.Add(time.Minute)))
		Expect(t.update("shoot", start.Add(time.Hour), map[types.UID]bool{"a": notReady})).To(HaveKeyWithValue(types.UID("a"), start.Add(time.Minute)))
	})

	It("drops nodes that aren't broken anymore", func() {
		t.update("shoot", start, map[types.UID]bool{"a": ready, "b": ready})
		t.update("shoot", start, map[types.UID]bool{"b": ready})
		Expect(t.shoots["shoot"].since).To(Equal(map[types.UID]time.Time{"b": start}))
	})

	It("keeps nothing for a shoot without broken nodes", func() {
		t.update("shoot", start, map[types.UID]bool{"a": ready})
		t.update("shoot", start, nil)
		Expect(t.shoots).To(BeEmpty())

		t.update("shoot", start, map[types.UID]bool{"a": notReady})
		Expect(t.shoots).To(BeEmpty())
	})

	It("drops shoots that weren't checked for a day", func() {
		for i := range 100 {
			t.update(fmt.Sprintf("deleted-%d", i), start, map[types.UID]bool{"a": ready})
		}
		t.update("alive", start, map[types.UID]bool{"a": ready})

		t.update("alive", start.Add(24*time.Hour), map[types.UID]bool{"a": ready})
		Expect(t.shoots).To(HaveLen(101))

		t.update("alive", start.Add(24*time.Hour+time.Second), map[types.UID]bool{"a": ready})
		Expect(t.shoots).To(HaveLen(1))
		Expect(t.shoots["alive"].since).To(HaveKeyWithValue(types.UID("a"), start))
	})
})
