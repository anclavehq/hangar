package cluster

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/storage"
)

func listAll(t *testing.T, store *ClusteredMetadataStore, start string) (map[string]string, []string) {
	t.Helper()
	values := map[string]string{}
	var order []string
	err := store.ListRaw("metadata:b/", start, func(k, v []byte) bool {
		values[string(k)] = string(v)
		order = append(order, string(k))
		return true
	})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	return values, order
}

func TestListMergesTheNewestCopyOfEachRecord(t *testing.T) {
	tc := startMetadataTestCluster(t, "a", "b", "c")
	now := clockAt(time.Now())

	tc.peers["a"].seed("k1", "old", now)
	tc.peers["b"].seed("k1", "new", now+10)
	tc.peers["a"].seed("k2", "deleted", now)
	tc.peers["c"].seed("k2", "", now+10)
	tc.peers["c"].seed("k3", "only-c", now)

	values, order := listAll(t, tc.store, "")
	want := map[string]string{"metadata:b/k1": "new", "metadata:b/k3": "only-c"}
	if fmt.Sprint(values) != fmt.Sprint(want) {
		t.Fatalf("listing = %v, want %v", values, want)
	}
	if !slices.IsSorted(order) {
		t.Fatalf("listing order %v is not sorted", order)
	}

	values, _ = listAll(t, tc.store, "metadata:b/k2")
	if _, ok := values["metadata:b/k1"]; ok || values["metadata:b/k3"] != "only-c" {
		t.Fatalf("listing from k2 = %v, want only k3", values)
	}
}

func TestListFailsWhenMoreMembersThanToleratedAreDown(t *testing.T) {
	tc := startMetadataTestCluster(t, "a", "b", "c")
	tc.peers["a"].seed("k1", "v", clockAt(time.Now()))

	tc.setStatus("c", StatusDown)
	if values, _ := listAll(t, tc.store, ""); values["metadata:b/k1"] != "v" {
		t.Fatalf("listing with one member down = %v", values)
	}

	tc.setStatus("b", StatusDown)
	err := tc.store.ListRaw("metadata:b/", "", func(_, _ []byte) bool { return true })
	if !errors.Is(err, storage.ErrDrivesUnavailable) {
		t.Fatalf("listing with two members down: err=%v, want ErrDrivesUnavailable", err)
	}
}

// keyOwnedWithout returns a key whose owners leave out every node given.
func keyOwnedWithout(t *testing.T, store *ClusteredMetadataStore, nodes ...NodeID) string {
	t.Helper()
	for i := range 1000 {
		key := fmt.Sprintf("k%d", i)
		owners := store.owners("b", key)
		if !slices.ContainsFunc(nodes, func(id NodeID) bool { return slices.Contains(owners, id) }) {
			return key
		}
	}
	t.Fatalf("no key leaves %v out of its owners", nodes)
	return ""
}

func TestListIgnoresALeftoverCopyOutsideTheOwners(t *testing.T) {
	tc := startMetadataTestCluster(t, "a", "b", "c", "d")
	key := keyOwnedWithout(t, tc.store, "d")
	tc.peers["d"].seed(key, "leftover", clockAt(time.Now()))

	if values, _ := listAll(t, tc.store, ""); len(values) != 0 {
		t.Fatalf("listing = %v, want the leftover ignored", values)
	}

	tc.setSynced("a", 0)
	if values, _ := listAll(t, tc.store, ""); values["metadata:b/"+key] != "leftover" {
		t.Fatalf("listing during a handoff = %v, want the former owner's copy", values)
	}
}

func TestReadFindsARecordOnItsFormerOwnersDuringAHandoff(t *testing.T) {
	tc := startMetadataTestCluster(t, "a", "b", "c", "d", "e")
	key := keyOwnedWithout(t, tc.store, "d", "e")
	tc.peers["d"].seed(key, "moved", clockAt(time.Now()))
	tc.peers["e"].seed(key, "moved", clockAt(time.Now()))

	if _, err := tc.store.GetRaw("b", key); err == nil {
		t.Fatal("a copy outside the owners was read once every member handed off")
	}

	tc.setSynced("b", 0)
	got, err := tc.store.GetRaw("b", key)
	if err != nil || string(got) != "moved" {
		t.Fatalf("read during a handoff = %q, %v; want moved", got, err)
	}
	waitFor(t, 5*time.Second, "owners repaired", func() bool {
		for _, owner := range tc.store.owners("b", key) {
			if tc.peers[owner].value(key) != "moved" {
				return false
			}
		}
		return true
	})
}
