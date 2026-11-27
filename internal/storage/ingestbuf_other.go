//go:build !linux

package storage

func newIngestBuffers(int) *ingestBuffers {
	return newHeapIngestBuffers()
}

func (b *ingestBuffers) releasePages() error {
	b.dropHeapPages()
	return nil
}
