package cluster

import (
	"fmt"
	"sync"
	"testing"
)

func TestConcurrentWritersConvergeOnEveryNode(t *testing.T) {
	clock := newManualClock()
	nodes := []*replicationLog{
		openTestLog(t, "a", clock),
		openTestLog(t, "b", clock),
		openTestLog(t, "c", clock),
	}
	keys := []string{"s3key:1", "s3key:2", "iamuser:3", "bucket:4", "cors:5"}

	var wg sync.WaitGroup
	for n, node := range nodes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 200 {
				key := []byte(keys[(i+n)%len(keys)])
				var err error
				if i%3 == 0 {
					err = node.db.Delete(key)
				} else {
					err = node.db.Put(key, []byte(fmt.Sprintf("%s-%d", node.self, i)))
				}
				if err != nil {
					t.Errorf("write %s on %s: %v", key, node.self, err)
					return
				}
			}
		}()
	}
	wg.Wait()

	for range 3 {
		for _, from := range nodes {
			for _, to := range nodes {
				if from != to {
					pullAll(t, from, to)
				}
			}
		}
	}

	for _, key := range keys {
		want, wantFound := valueOf(t, nodes[0].db, key)
		for _, node := range nodes[1:] {
			got, found := valueOf(t, node.db, key)
			if got != want || found != wantFound {
				t.Errorf("%s: %s holds (%q, %v), a holds (%q, %v)", key, node.self, got, found, want, wantFound)
			}
		}
	}
}
